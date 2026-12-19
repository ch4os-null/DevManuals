package handlers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"devmanuals/internal/db"
	"devmanuals/internal/models"
	"devmanuals/internal/services"
	"devmanuals/internal/views"
)

const genericResendMessage = "If a paid order matches that email and reference, we've sent fresh download links to your inbox. Please check your spam folder as well."

// HandleCheckoutInitialize serves POST /checkout/initialize.
// It strictly looks up price_kobo from SQLite and never trusts amounts from the client.
func (s *Server) HandleCheckoutInitialize(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		s.checkoutError(w, r, http.StatusBadRequest, "Invalid form submission. Please try again.")
		return
	}

	slug := strings.TrimSpace(r.FormValue("product_slug"))
	buyerName := strings.TrimSpace(r.FormValue("buyer_name"))
	buyerEmail := strings.ToLower(strings.TrimSpace(r.FormValue("buyer_email")))

	if slug == "" {
		s.checkoutError(w, r, http.StatusBadRequest, "Missing product selection.")
		return
	}
	if len(buyerName) < 2 || len(buyerName) > 120 {
		s.checkoutError(w, r, http.StatusBadRequest, "Please enter your full name.")
		return
	}
	if addr, err := mail.ParseAddress(buyerEmail); err != nil || addr.Address == "" || strings.ContainsAny(buyerEmail, " \t\r\n") {
		s.checkoutError(w, r, http.StatusBadRequest, "Please enter a valid email address.")
		return
	}

	ctx := r.Context()
	product, err := db.GetProductBySlug(ctx, s.DB, slug)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.checkoutError(w, r, http.StatusNotFound, "This manual is no longer available.")
			return
		}
		s.Logger.Error("checkout product lookup failed", "slug", slug, "error", err)
		s.checkoutError(w, r, http.StatusInternalServerError, "Unable to process checkout right now.")
		return
	}

	if !s.Paystack.IsConfigured() {
		s.Logger.Error("checkout attempted without PAYSTACK_SECRET_KEY configured")
		s.checkoutError(w, r, http.StatusServiceUnavailable, "Payment gateway is not configured yet. Please set PAYSTACK_SECRET_KEY.")
		return
	}

	orderID, err := generateID("ord")
	if err != nil {
		s.Logger.Error("generate order id failed", "error", err)
		s.checkoutError(w, r, http.StatusInternalServerError, "Unable to create order.")
		return
	}

	reference, err := generateReference()
	if err != nil {
		s.Logger.Error("generate paystack reference failed", "error", err)
		s.checkoutError(w, r, http.StatusInternalServerError, "Unable to create order reference.")
		return
	}

	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.DB.ExecContext(ctx, `
		INSERT INTO orders (id, paystack_reference, product_id, buyer_name, buyer_email, amount_kobo, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, orderID, reference, product.ID, buyerName, buyerEmail, product.PriceKobo, models.OrderStatusPending, now)
	if err != nil {
		s.Logger.Error("insert pending order failed", "reference", reference, "error", err)
		s.checkoutError(w, r, http.StatusInternalServerError, "Unable to save your order. Please try again.")
		return
	}

	callbackURL := fmt.Sprintf("%s/order/success?reference=%s", s.Config.AppURL, url.QueryEscape(reference))
	psResp, err := s.Paystack.InitializeTransaction(ctx, services.InitializeRequest{
		Email:       buyerEmail,
		Amount:      product.PriceKobo, // Always sourced from SQLite
		Reference:   reference,
		CallbackURL: callbackURL,
		Currency:    "NGN",
		Metadata: map[string]any{
			"order_id":     orderID,
			"product_id":   product.ID,
			"product_slug": product.Slug,
			"buyer_name":   buyerName,
		},
	})
	if err != nil {
		s.Logger.Error("paystack initialize failed", "reference", reference, "error", err)
		_, _ = s.DB.ExecContext(ctx, `UPDATE orders SET status = ? WHERE id = ? AND status = ?`,
			models.OrderStatusFailed, orderID, models.OrderStatusPending)
		s.checkoutError(w, r, http.StatusBadGateway, "Could not connect to Paystack. Please try again in a moment.")
		return
	}

	authURL := psResp.Data.AuthorizationURL
	if s.Config.IsProduction() && !strings.HasPrefix(strings.ToLower(authURL), "https://") {
		s.Logger.Error("rejected non-HTTPS paystack authorization_url in production", "reference", reference)
		s.checkoutError(w, r, http.StatusBadGateway, "Payment gateway returned an insecure redirect URL.")
		return
	}
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", authURL)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, authURL, http.StatusSeeOther)
}

func (s *Server) checkoutError(w http.ResponseWriter, r *http.Request, status int, msg string) {
	if isHTMX(r) {
		// Return 200 on HTMX inline validation swap so HTMX renders the feedback alert directly.
		s.render(w, r, http.StatusOK, views.CheckoutFeedback(msg))
		return
	}
	http.Error(w, msg, status)
}

// HandleOrderSuccess serves GET /order/success?reference=...
func (s *Server) HandleOrderSuccess(w http.ResponseWriter, r *http.Request) {
	data := s.loadOrderStatusData(r.Context(), strings.TrimSpace(r.URL.Query().Get("reference")))
	s.render(w, r, http.StatusOK, views.SuccessPage(data))
}

// HandleOrderStatus serves GET /order/status?reference=... for HTMX 2s polling.
func (s *Server) HandleOrderStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	data := s.loadOrderStatusData(r.Context(), strings.TrimSpace(r.URL.Query().Get("reference")))
	s.render(w, r, http.StatusOK, views.OrderStatusPanel(data))
}

func (s *Server) loadOrderStatusData(ctx context.Context, reference string) views.SuccessPageData {
	data := views.SuccessPageData{
		Reference: reference,
	}
	if reference == "" {
		data.NotFound = true
		return data
	}

	order, err := db.GetOrderByReference(ctx, s.DB, reference)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			s.Logger.Error("load order status failed", "reference", reference, "error", err)
		}
		data.NotFound = true
		return data
	}
	data.Order = order

	if product, err := db.GetProductByID(ctx, s.DB, order.ProductID); err == nil {
		data.ProductTitle = product.Title
	} else {
		data.ProductTitle = "DevManuals Edition"
	}

	if order.Status == models.OrderStatusPaid {
		links, err := db.ListLatestDownloadLinksForOrder(ctx, s.DB, order.ID, s.Config.AppURL)
		if err != nil {
			s.Logger.Error("list download links failed", "order_id", order.ID, "error", err)
		} else {
			data.Links = links
		}
	}

	return data
}

// HandleResendPage serves GET /resend-link.
func (s *Server) HandleResendPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, views.ResendPage(views.ResendPageData{}))
}

// HandleResendSubmit serves POST /resend-link.
// It issues fresh 24h tokens (max 3 downloads) if a paid order matches email + reference,
// and ALWAYS returns the same generic success message to prevent order enumeration.
func (s *Server) HandleResendSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		s.renderResendResponse(w, r, views.ResendPageData{ErrorMsg: "Invalid form submission."})
		return
	}

	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	reference := strings.TrimSpace(r.FormValue("reference"))

	if _, err := mail.ParseAddress(email); err != nil || reference == "" {
		s.renderResendResponse(w, r, views.ResendPageData{ErrorMsg: "Please enter both a valid email address and your order reference."})
		return
	}

	ctx := r.Context()
	if err := s.tryIssueResendTokens(ctx, email, reference); err != nil {
		s.Logger.Error("resend token flow failed", "reference", reference, "error", err)
	}

	s.renderResendResponse(w, r, views.ResendPageData{
		Submitted: true,
		Message:   genericResendMessage,
	})
}

func (s *Server) renderResendResponse(w http.ResponseWriter, r *http.Request, data views.ResendPageData) {
	if isHTMX(r) {
		s.render(w, r, http.StatusOK, views.ResendFeedback(data))
		return
	}
	s.render(w, r, http.StatusOK, views.ResendPage(data))
}

func (s *Server) tryIssueResendTokens(ctx context.Context, email, reference string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin resend tx: %w", err)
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
		WHERE lower(o.buyer_email) = ? AND o.paystack_reference = ? AND o.status = 'paid'
	`, email, reference).Scan(
		&order.ID, &order.PaystackReference, &order.ProductID, &order.BuyerName, &order.BuyerEmail, &order.AmountKobo, &order.Status,
		&product.ID, &product.Slug, &product.Title, &isBundle, &product.FilePath, &pageCount,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil // No matching paid order: silently return generic message.
		}
		return fmt.Errorf("query matching order: %w", err)
	}
	product.IsBundle = isBundle == 1
	if pageCount.Valid && pageCount.Int64 > 0 {
		v := int(pageCount.Int64)
		product.PageCount = &v
	}

	// Fresh tokens: valid 24h, max 3 downloads.
	links, err := s.mintTokensTx(ctx, tx, order.ID, &product, 24*time.Hour, 3)
	if err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit resend tx: %w", err)
	}

	if err := s.Email.SendOrderLinks(ctx, order.BuyerEmail, order.BuyerName, order.PaystackReference, product.Title, order.AmountKobo, links, true); err != nil {
		s.Logger.Error("send resend email failed", "order_id", order.ID, "error", err)
	}
	return nil
}
