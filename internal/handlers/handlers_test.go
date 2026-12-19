package handlers

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"devmanuals/internal/config"
	"devmanuals/internal/db"
	"devmanuals/internal/models"
	"devmanuals/internal/services"
)

func newTestServer(t *testing.T, paystackURL string) (*Server, *http.ServeMux) {
	t.Helper()

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	booksDir := filepath.Join(tmpDir, "private_books")
	if err := os.MkdirAll(booksDir, 0o750); err != nil {
		t.Fatalf("mkdir booksDir: %v", err)
	}

	sqlDB, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := db.Migrate(sqlDB); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	if err := db.Seed(context.Background(), sqlDB); err != nil {
		t.Fatalf("db.Seed: %v", err)
	}

	cfg := &config.Config{
		Env:               "development",
		Port:              "8080",
		AppURL:            "http://localhost:8080",
		DatabasePath:      dbPath,
		PrivateBooksDir:   booksDir,
		PaystackSecretKey: "sk_test_secret_123456",
		PaystackBaseURL:   paystackURL,
		ResendAPIKey:      "", // Console fallback during tests
		ResendFromEmail:   "DevManuals <manuals@devmanuals.dev>",
		ResendBaseURL:     "https://api.resend.com",
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ps := services.NewPaystackClient(cfg.PaystackSecretKey, cfg.PaystackBaseURL)
	email := services.NewEmailService(cfg.ResendAPIKey, cfg.ResendFromEmail, cfg.ResendBaseURL, logger)
	srv := NewServer(cfg, sqlDB, ps, email, logger)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.HandleHome)
	mux.HandleFunc("GET /books/{slug}", srv.HandleBookDetail)
	mux.HandleFunc("POST /checkout/initialize", srv.HandleCheckoutInitialize)
	mux.HandleFunc("POST /webhooks/paystack", srv.HandlePaystackWebhook)
	mux.HandleFunc("GET /order/success", srv.HandleOrderSuccess)
	mux.HandleFunc("GET /order/status", srv.HandleOrderStatus)
	mux.HandleFunc("GET /resend-link", srv.HandleResendPage)
	mux.HandleFunc("POST /resend-link", srv.HandleResendSubmit)
	mux.HandleFunc("GET /downloads/{token}", srv.HandleDownload)
	mux.HandleFunc("GET /health", srv.HandleHealth)

	return srv, mux
}

func signPaystack(secret string, body []byte) string {
	mac := hmac.New(sha512.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestSeedIdempotentAndBundleExcludesPython(t *testing.T) {
	srv, _ := newTestServer(t, "https://api.paystack.co")
	ctx := context.Background()

	// Seed again to prove idempotency.
	if err := db.Seed(ctx, srv.DB); err != nil {
		t.Fatalf("second seed failed: %v", err)
	}

	products, err := db.ListActiveProducts(ctx, srv.DB)
	if err != nil {
		t.Fatalf("ListActiveProducts: %v", err)
	}
	if len(products) != 8 {
		t.Fatalf("expected 8 products (7 books + 1 bundle), got %d", len(products))
	}

	bundle, err := db.GetProductBySlug(ctx, srv.DB, "web-js-5-book-bundle")
	if err != nil {
		t.Fatalf("get bundle: %v", err)
	}
	if bundle.PriceKobo != 2250000 || bundle.FilePath != "" || !bundle.IsBundle {
		t.Fatalf("unexpected bundle fields: %+v", bundle)
	}

	books, err := db.ListBundleBooks(ctx, srv.DB, bundle.ID)
	if err != nil {
		t.Fatalf("ListBundleBooks: %v", err)
	}
	if len(books) != 5 {
		t.Fatalf("expected 5 books in bundle, got %d", len(books))
	}

	var total int64
	for _, b := range books {
		if strings.Contains(b.Slug, "python") {
			t.Fatalf("bundle must not contain Python book: %s", b.Slug)
		}
		total += b.PriceKobo
	}
	if total-bundle.PriceKobo != 1000000 {
		t.Fatalf("expected savings of 1000000 kobo (₦10,000), got %d", total-bundle.PriceKobo)
	}
}

func TestCheckoutIgnoresFrontendPrice(t *testing.T) {
	var capturedAmount int64
	var capturedRef string
	var capturedCallback string

	mockPaystack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/transaction/initialize" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Amount      int64  `json:"amount"`
			Reference   string `json:"reference"`
			CallbackURL string `json:"callback_url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode paystack req: %v", err)
		}
		capturedAmount = req.Amount
		capturedRef = req.Reference
		capturedCallback = req.CallbackURL

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":  true,
			"message": "Authorization URL created",
			"data": map[string]string{
				"authorization_url": "https://checkout.paystack.com/test123",
				"access_code":       "test123",
				"reference":         req.Reference,
			},
		})
	}))
	defer mockPaystack.Close()

	srv, mux := newTestServer(t, mockPaystack.URL)

	// Attempt to spoof price via form fields.
	form := url.Values{}
	form.Set("product_slug", "javascript-beginners")
	form.Set("buyer_name", "Ada Lovelace")
	form.Set("buyer_email", "Ada@Example.com")
	form.Set("amount", "100")
	form.Set("price_kobo", "1")

	req := httptest.NewRequest(http.MethodPost, "/checkout/initialize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with HX-Redirect, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("HX-Redirect"); got != "https://checkout.paystack.com/test123" {
		t.Fatalf("unexpected HX-Redirect: %q", got)
	}
	if capturedAmount != 750000 {
		t.Fatalf("expected server-verified amount 750000 kobo, got %d", capturedAmount)
	}
	if !strings.HasPrefix(capturedRef, "DM-") {
		t.Fatalf("expected reference starting with DM-, got %q", capturedRef)
	}
	if !strings.Contains(capturedCallback, "/order/success?reference="+capturedRef) {
		t.Fatalf("unexpected callback URL: %q", capturedCallback)
	}

	order, err := db.GetOrderByReference(context.Background(), srv.DB, capturedRef)
	if err != nil {
		t.Fatalf("GetOrderByReference: %v", err)
	}
	if order.AmountKobo != 750000 || order.Status != models.OrderStatusPending || order.BuyerEmail != "ada@example.com" {
		t.Fatalf("unexpected stored order: %+v", order)
	}
}

func TestWebhookSignatureIdempotencyAndBundleTokens(t *testing.T) {
	srv, mux := newTestServer(t, "https://api.paystack.co")
	ctx := context.Background()

	bundle, err := db.GetProductBySlug(ctx, srv.DB, "web-js-5-book-bundle")
	if err != nil {
		t.Fatalf("get bundle: %v", err)
	}
	ref := "DM-TESTBUNDLE01"
	_, err = srv.DB.ExecContext(ctx, `
		INSERT INTO orders (id, paystack_reference, product_id, buyer_name, buyer_email, amount_kobo, status)
		VALUES ('ord_1', ?, ?, 'Grace Hopper', 'grace@example.com', ?, 'pending')
	`, ref, bundle.ID, bundle.PriceKobo)
	if err != nil {
		t.Fatalf("insert order: %v", err)
	}

	makeWebhook := func(amount int64, sig string) *httptest.ResponseRecorder {
		payload, _ := json.Marshal(map[string]any{
			"event": "charge.success",
			"data": map[string]any{
				"reference": ref,
				"amount":    amount,
				"currency":  "NGN",
				"status":    "success",
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/webhooks/paystack", bytes.NewReader(payload))
		if sig == "VALID" {
			sig = signPaystack(srv.Config.PaystackSecretKey, payload)
		}
		if sig != "" {
			req.Header.Set("x-paystack-signature", sig)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Invalid signature -> 401
	if rec := makeWebhook(bundle.PriceKobo, "deadbeef"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad signature, got %d", rec.Code)
	}

	// 2. Underpaid -> 400 and stays pending
	if rec := makeWebhook(bundle.PriceKobo-1, "VALID"); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for underpaid webhook, got %d", rec.Code)
	}
	order, _ := db.GetOrderByReference(ctx, srv.DB, ref)
	if order.Status != models.OrderStatusPending {
		t.Fatalf("expected order to remain pending, got %s", order.Status)
	}

	// 3. Valid webhook -> 200, order paid, 5 tokens minted (no Python)
	if rec := makeWebhook(bundle.PriceKobo, "VALID"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid webhook, got %d: %s", rec.Code, rec.Body.String())
	}

	order, _ = db.GetOrderByReference(ctx, srv.DB, ref)
	if order.Status != models.OrderStatusPaid {
		t.Fatalf("expected order paid, got %s", order.Status)
	}

	var tokenCount int
	if err := srv.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM download_tokens WHERE order_id = 'ord_1'`).Scan(&tokenCount); err != nil {
		t.Fatalf("count tokens: %v", err)
	}
	if tokenCount != 5 {
		t.Fatalf("expected 5 tokens for bundle, got %d", tokenCount)
	}

	links, err := db.ListLatestDownloadLinksForOrder(ctx, srv.DB, "ord_1", srv.Config.AppURL)
	if err != nil {
		t.Fatalf("list links: %v", err)
	}
	for _, l := range links {
		if strings.Contains(l.ProductSlug, "python") {
			t.Fatalf("bundle token unexpectedly issued for Python book: %s", l.ProductSlug)
		}
		if l.MaxDownloads != 5 {
			t.Fatalf("expected max_downloads=5, got %d", l.MaxDownloads)
		}
		if time.Until(l.ExpiresAt) < 47*time.Hour {
			t.Fatalf("expected ~48h expiry, got %v", l.ExpiresAt)
		}
	}

	// 4. Duplicate webhook -> 200 idempotent, still 5 tokens
	if rec := makeWebhook(bundle.PriceKobo, "VALID"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for duplicate webhook, got %d", rec.Code)
	}
	if err := srv.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM download_tokens WHERE order_id = 'ord_1'`).Scan(&tokenCount); err != nil {
		t.Fatalf("recount tokens: %v", err)
	}
	if tokenCount != 5 {
		t.Fatalf("duplicate webhook must not mint extra tokens; got %d", tokenCount)
	}
}

func TestDownloadSecurityAndLimits(t *testing.T) {
	srv, mux := newTestServer(t, "https://api.paystack.co")
	ctx := context.Background()

	// Check path traversal guards directly.
	badPaths := []string{
		"../secret.pdf",
		`..\secret.pdf`,
		"/etc/passwd",
		`\secret.pdf`,
		`C:\Windows\System32\cmd.exe`,
		"sub/../../secret.pdf",
		".",
		"..",
		"bad\x00.pdf",
		"",
	}
	for _, bad := range badPaths {
		if _, err := resolveSafeBookPath(srv.Config.PrivateBooksDir, bad); err == nil {
			t.Fatalf("expected path traversal rejection for %q", bad)
		}
	}

	// Write a real tiny PDF file inside PRIVATE_BOOKS_DIR.
	pdfBytes := []byte("%PDF-1.4\n%DevManuals test file\n")
	if err := os.WriteFile(filepath.Join(srv.Config.PrivateBooksDir, "html-beginners.pdf"), pdfBytes, 0o600); err != nil {
		t.Fatalf("write test pdf: %v", err)
	}

	book, err := db.GetProductBySlug(ctx, srv.DB, "html-beginners")
	if err != nil {
		t.Fatalf("get book: %v", err)
	}
	_, err = srv.DB.ExecContext(ctx, `
		INSERT INTO orders (id, paystack_reference, product_id, buyer_name, buyer_email, amount_kobo, status)
		VALUES ('ord_dl', 'DM-DLTEST', ?, 'Alan Turing', 'alan@example.com', ?, 'paid')
	`, book.ID, book.PriceKobo)
	if err != nil {
		t.Fatalf("insert order: %v", err)
	}

	validTok := "valid-token-abc"
	future := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	_, err = srv.DB.ExecContext(ctx, `
		INSERT INTO download_tokens (id, order_id, product_id, token, max_downloads, download_count, expires_at)
		VALUES ('tok_1', 'ord_dl', ?, ?, 2, 0, ?)
	`, book.ID, validTok, future)
	if err != nil {
		t.Fatalf("insert valid token: %v", err)
	}

	expiredTok := "expired-token-xyz"
	past := time.Now().UTC().Add(-1 * time.Hour).Format(time.RFC3339)
	_, err = srv.DB.ExecContext(ctx, `
		INSERT INTO download_tokens (id, order_id, product_id, token, max_downloads, download_count, expires_at)
		VALUES ('tok_2', 'ord_dl', ?, ?, 5, 0, ?)
	`, book.ID, expiredTok, past)
	if err != nil {
		t.Fatalf("insert expired token: %v", err)
	}

	// First two downloads succeed.
	for i := 1; i <= 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/downloads/"+validTok, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("download %d expected 200, got %d: %s", i, rec.Code, rec.Body.String())
		}
		if !bytes.Equal(rec.Body.Bytes(), pdfBytes) {
			t.Fatalf("download %d returned unexpected bytes", i)
		}
		if !strings.Contains(rec.Header().Get("Content-Disposition"), "attachment") {
			t.Fatalf("missing attachment header: %q", rec.Header().Get("Content-Disposition"))
		}
		if !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("missing no-store cache header: %q", rec.Header().Get("Cache-Control"))
		}
	}

	// Third download exceeds limit -> 410 Gone.
	req := httptest.NewRequest(http.MethodGet, "/downloads/"+validTok, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("expected 410 after max downloads, got %d", rec.Code)
	}

	// Expired token -> 410 Gone.
	reqExp := httptest.NewRequest(http.MethodGet, "/downloads/"+expiredTok, nil)
	recExp := httptest.NewRecorder()
	mux.ServeHTTP(recExp, reqExp)
	if recExp.Code != http.StatusGone {
		t.Fatalf("expected 410 for expired token, got %d", recExp.Code)
	}

	// Missing token -> 404.
	reqMiss := httptest.NewRequest(http.MethodGet, "/downloads/does-not-exist", nil)
	recMiss := httptest.NewRecorder()
	mux.ServeHTTP(recMiss, reqMiss)
	if recMiss.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown token, got %d", recMiss.Code)
	}
}

func TestResendLinkGenericAndFreshTokens(t *testing.T) {
	srv, mux := newTestServer(t, "https://api.paystack.co")
	ctx := context.Background()

	book, _ := db.GetProductBySlug(ctx, srv.DB, "python-general")
	_, err := srv.DB.ExecContext(ctx, `
		INSERT INTO orders (id, paystack_reference, product_id, buyer_name, buyer_email, amount_kobo, status)
		VALUES ('ord_rs', 'DM-RESEND1', ?, 'Linus', 'linus@example.com', ?, 'paid')
	`, book.ID, book.PriceKobo)
	if err != nil {
		t.Fatalf("insert order: %v", err)
	}

	postResend := func(email, ref string) string {
		form := url.Values{"email": {email}, "reference": {ref}}
		req := httptest.NewRequest(http.MethodPost, "/resend-link", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("resend expected 200, got %d", rec.Code)
		}
		return rec.Body.String()
	}

	bodyMiss := postResend("nobody@example.com", "DM-WRONG")
	bodyHit := postResend("LINUS@example.com", "DM-RESEND1")
	if bodyMiss != bodyHit {
		t.Fatalf("resend must return identical generic message for hit and miss")
	}

	var count, maxDL int
	var expRaw string
	err = srv.DB.QueryRowContext(ctx, `
		SELECT COUNT(*), MAX(max_downloads), MAX(expires_at) FROM download_tokens WHERE order_id = 'ord_rs'
	`).Scan(&count, &maxDL, &expRaw)
	if err != nil {
		t.Fatalf("query resend token: %v", err)
	}
	if count != 1 || maxDL != 3 {
		t.Fatalf("expected 1 fresh token with max_downloads=3, got count=%d max=%d", count, maxDL)
	}
	exp := db.ParseSQLiteTime(expRaw)
	if time.Until(exp) < 23*time.Hour || time.Until(exp) > 25*time.Hour {
		t.Fatalf("expected ~24h resend token expiry, got %v", exp)
	}
}

func TestOrderStatusPollingAndPages(t *testing.T) {
	srv, mux := newTestServer(t, "https://api.paystack.co")
	ctx := context.Background()

	// Health
	hRec := httptest.NewRecorder()
	mux.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if hRec.Code != http.StatusOK || !strings.Contains(hRec.Body.String(), `"ok"`) {
		t.Fatalf("health check failed: %d %s", hRec.Code, hRec.Body.String())
	}

	// Home
	homeRec := httptest.NewRecorder()
	mux.ServeHTTP(homeRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if homeRec.Code != http.StatusOK {
		t.Fatalf("home expected 200, got %d", homeRec.Code)
	}
	homeBody := homeRec.Body.String()
	for _, want := range []string{"Dev</span><span", "Read better.", "Build better.", "SAVE ₦10,000", "Complete 5-Book Web", "// THE CATALOG", "For developers who learn by building."} {
		if !strings.Contains(homeBody, want) {
			t.Fatalf("home page missing %q", want)
		}
	}

	// HTMX Category filter (Python only -> 2 books, no bundle)
	filterReq := httptest.NewRequest(http.MethodGet, "/?category=python&sort=featured", nil)
	filterReq.Header.Set("HX-Request", "true")
	filterReq.Header.Set("HX-Target", "catalog-content")
	filterRec := httptest.NewRecorder()
	mux.ServeHTTP(filterRec, filterReq)
	if filterRec.Code != http.StatusOK {
		t.Fatalf("filter expected 200, got %d", filterRec.Code)
	}
	filterBody := filterRec.Body.String()
	if !strings.Contains(filterBody, "General Python for Programming") || !strings.Contains(filterBody, "Python for Web Development") {
		t.Fatalf("python filter missing expected python books")
	}
	if strings.Contains(filterBody, "HTML for Beginners") || strings.Contains(filterBody, "Complete 5-Book Web") {
		t.Fatalf("python filter should exclude non-python books and bundle")
	}

	// Sort: price_asc puts ₦5,000 HTML before ₦22,500 Bundle
	sortReq := httptest.NewRequest(http.MethodGet, "/?category=all&sort=price_asc", nil)
	sortReq.Header.Set("HX-Request", "true")
	sortReq.Header.Set("HX-Target", "catalog-content")
	sortRec := httptest.NewRecorder()
	mux.ServeHTTP(sortRec, sortReq)
	sortBody := sortRec.Body.String()
	htmlIdx := strings.Index(sortBody, "HTML for Beginners")
	bundleIdx := strings.Index(sortBody, "Complete 5-Book Web")
	if htmlIdx < 0 || bundleIdx < 0 || htmlIdx > bundleIdx {
		t.Fatalf("price_asc sort should place HTML (₦5,000) before bundle (₦22,500)")
	}

	// Book detail
	bookRec := httptest.NewRecorder()
	mux.ServeHTTP(bookRec, httptest.NewRequest(http.MethodGet, "/books/javascript-beginners", nil))
	if bookRec.Code != http.StatusOK || !strings.Contains(bookRec.Body.String(), `hx-post="/checkout/initialize"`) {
		t.Fatalf("book page missing HTMX checkout form (status %d)", bookRec.Code)
	}

	// Pending polling
	book, _ := db.GetProductBySlug(ctx, srv.DB, "css-beginners")
	_, _ = srv.DB.ExecContext(ctx, `
		INSERT INTO orders (id, paystack_reference, product_id, buyer_name, buyer_email, amount_kobo, status)
		VALUES ('ord_poll', 'DM-POLL1', ?, 'Buyer', 'buyer@example.com', ?, 'pending')
	`, book.ID, book.PriceKobo)

	pollRec := httptest.NewRecorder()
	mux.ServeHTTP(pollRec, httptest.NewRequest(http.MethodGet, "/order/status?reference=DM-POLL1", nil))
	if !strings.Contains(pollRec.Body.String(), `hx-trigger="every 2s"`) {
		t.Fatalf("pending order status should include HTMX 2s polling trigger")
	}

	// Mark paid + add token -> stops polling and shows download button
	_, _ = srv.DB.ExecContext(ctx, `UPDATE orders SET status = 'paid' WHERE id = 'ord_poll'`)
	_, _ = srv.DB.ExecContext(ctx, `
		INSERT INTO download_tokens (id, order_id, product_id, token, max_downloads, download_count, expires_at)
		VALUES ('tok_poll', 'ord_poll', ?, 'poll-tok-123', 5, 0, ?)
	`, book.ID, time.Now().UTC().Add(48*time.Hour).Format(time.RFC3339))

	paidRec := httptest.NewRecorder()
	mux.ServeHTTP(paidRec, httptest.NewRequest(http.MethodGet, "/order/status?reference=DM-POLL1", nil))
	if strings.Contains(paidRec.Body.String(), `hx-trigger="every 2s"`) {
		t.Fatalf("paid order status should stop polling")
	}
	if !strings.Contains(paidRec.Body.String(), `/downloads/poll-tok-123`) {
		t.Fatalf("paid order status missing download link")
	}
}

var _ = sql.ErrNoRows
