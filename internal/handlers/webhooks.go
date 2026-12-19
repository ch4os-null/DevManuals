package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"devmanuals/internal/db"
	"devmanuals/internal/models"
)

const maxWebhookBodyBytes = 2 << 20 // 2 MiB

type paystackWebhookEvent struct {
	Event string `json:"event"`
	Data  struct {
		Reference string `json:"reference"`
		Amount    int64  `json:"amount"`
		Currency  string `json:"currency"`
		Status    string `json:"status"`
	} `json:"data"`
}

// HandlePaystackWebhook serves POST /webhooks/paystack.
// It verifies HMAC SHA-512 signature, enforces idempotency, verifies amount >= order.amount_kobo,
// marks the order paid inside a transaction, mints download tokens, and sends the email receipt.
func (s *Server) HandlePaystackWebhook(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxWebhookBodyBytes)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		s.Logger.Warn("failed reading paystack webhook body", "error", err)
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	signature := r.Header.Get("x-paystack-signature")
	if !s.Paystack.VerifySignature(rawBody, signature) {
		s.Logger.Warn("invalid paystack webhook signature")
		http.Error(w, "Invalid signature", http.StatusUnauthorized)
		return
	}

	var evt paystackWebhookEvent
	if err := json.Unmarshal(rawBody, &evt); err != nil {
		s.Logger.Warn("invalid paystack webhook JSON", "error", err)
		http.Error(w, "Invalid payload", http.StatusBadRequest)
		return
	}

	// Acknowledge non-charge.success events cleanly so Paystack doesn't retry them.
	if evt.Event != "charge.success" {
		w.WriteHeader(http.StatusOK)
		return
	}

	ref := strings.TrimSpace(evt.Data.Reference)
	if ref == "" {
		http.Error(w, "Missing reference", http.StatusBadRequest)
		return
	}

	if evt.Data.Currency != "" && !strings.EqualFold(evt.Data.Currency, "NGN") {
		s.Logger.Warn("unexpected paystack currency", "reference", ref, "currency", evt.Data.Currency)
		http.Error(w, "Unexpected currency", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.Logger.Error("begin webhook tx failed", "reference", ref, "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	defer func() { _ = tx.Rollback() }()

	var order models.Order
	var product models.Product
	var isBundle int
	var pageCount sql.NullInt64
	err = tx.QueryRowContext(ctx, `
		SELECT o.id, o.paystack_reference, o.product_id, o.buyer_name, o.buyer_email, o.amount_kobo, o.status,
		       p.id, p.slug, p.title, p.is_bundle, COALESCE(p.file_path, ''), p.page_count
		FROM orders o
		JOIN products p ON p.id = o.product_id
		WHERE o.paystack_reference = ?
	`, ref).Scan(
		&order.ID, &order.PaystackReference, &order.ProductID, &order.BuyerName, &order.BuyerEmail, &order.AmountKobo, &order.Status,
		&product.ID, &product.Slug, &product.Title, &isBundle, &product.FilePath, &pageCount,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.Logger.Warn("paystack webhook for unknown order reference", "reference", ref)
			// Return 200 so unrelated Paystack test events do not retry forever.
			w.WriteHeader(http.StatusOK)
			return
		}
		s.Logger.Error("query order in webhook failed", "reference", ref, "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	product.IsBundle = isBundle == 1
	if pageCount.Valid && pageCount.Int64 > 0 {
		v := int(pageCount.Int64)
		product.PageCount = &v
	}

	// Idempotent: if order is already paid, return 200 immediately.
	if order.Status == models.OrderStatusPaid {
		s.Logger.Info("duplicate charge.success webhook ignored", "reference", ref)
		w.WriteHeader(http.StatusOK)
		return
	}

	// Verify paid amount covers the server-stored order amount (in kobo).
	if evt.Data.Amount < order.AmountKobo {
		s.Logger.Warn("underpaid paystack webhook rejected",
			"reference", ref,
			"expected_kobo", order.AmountKobo,
			"received_kobo", evt.Data.Amount,
		)
		http.Error(w, "Insufficient payment amount", http.StatusBadRequest)
		return
	}

	paidAt := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET status = ?, paid_at = ?
		WHERE id = ? AND status != ?
	`, models.OrderStatusPaid, paidAt, order.ID, models.OrderStatusPaid)
	if err != nil {
		s.Logger.Error("update order status to paid failed", "order_id", order.ID, "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		w.WriteHeader(http.StatusOK)
		return
	}

	// Initial tokens: valid 48h, max 5 downloads.
	links, err := s.mintTokensTx(ctx, tx, order.ID, &product, 48*time.Hour, 5)
	if err != nil {
		s.Logger.Error("mint download tokens failed", "order_id", order.ID, "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	if err := tx.Commit(); err != nil {
		s.Logger.Error("commit webhook tx failed", "order_id", order.ID, "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	s.Logger.Info("order marked paid and tokens issued",
		"order_id", order.ID,
		"reference", order.PaystackReference,
		"amount_kobo", order.AmountKobo,
		"tokens", len(links),
	)

	// Send receipt + links after commit so DB state is durable even if email temporarily fails.
	if err := s.Email.SendOrderLinks(
		ctx,
		order.BuyerEmail,
		order.BuyerName,
		order.PaystackReference,
		product.Title,
		order.AmountKobo,
		links,
		false,
	); err != nil {
		s.Logger.Error("failed sending order receipt email", "order_id", order.ID, "error", err)
	}

	w.WriteHeader(http.StatusOK)
}

// mintTokensTx creates download tokens inside tx for either a single book or all books in a bundle.
func (s *Server) mintTokensTx(
	ctx context.Context,
	tx *sql.Tx,
	orderID string,
	product *models.Product,
	ttl time.Duration,
	maxDownloads int,
) ([]models.DownloadLink, error) {
	var targets []models.Product
	// Single-file products (including combined bundle PDFs) mint 1 token directly.
	// Only expand bundle_items when a bundle has no combined file_path configured.
	if product.IsBundle && strings.TrimSpace(product.FilePath) == "" {
		books, err := db.ListBundleBooks(ctx, tx, product.ID)
		if err != nil {
			return nil, fmt.Errorf("list bundle books: %w", err)
		}
		if len(books) == 0 {
			return nil, fmt.Errorf("bundle %s has no linked books", product.Slug)
		}
		targets = books
	} else {
		targets = []models.Product{*product}
	}

	now := time.Now().UTC()
	expiresAt := now.Add(ttl)
	createdStr := now.Format(time.RFC3339)
	expiresStr := expiresAt.Format(time.RFC3339)
	baseURL := strings.TrimRight(s.Config.AppURL, "/")

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO download_tokens (id, order_id, product_id, token, max_downloads, download_count, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, 0, ?, ?)
	`)
	if err != nil {
		return nil, fmt.Errorf("prepare token insert: %w", err)
	}
	defer stmt.Close()

	links := make([]models.DownloadLink, 0, len(targets))
	for _, book := range targets {
		tokenID, err := generateID("tok")
		if err != nil {
			return nil, err
		}
		tokenVal, err := generateDownloadToken()
		if err != nil {
			return nil, err
		}

		if _, err := stmt.ExecContext(ctx, tokenID, orderID, book.ID, tokenVal, maxDownloads, expiresStr, createdStr); err != nil {
			return nil, fmt.Errorf("insert download token for %s: %w", book.Slug, err)
		}

		links = append(links, models.DownloadLink{
			ProductTitle:  book.Title,
			ProductSlug:   book.Slug,
			PageCount:     book.PageCount,
			Token:         tokenVal,
			URL:           fmt.Sprintf("%s/downloads/%s", baseURL, tokenVal),
			MaxDownloads:  maxDownloads,
			DownloadCount: 0,
			ExpiresAt:     expiresAt,
		})
	}

	return links, nil
}
