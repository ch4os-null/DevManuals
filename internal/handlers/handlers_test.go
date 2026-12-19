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
	"mime/multipart"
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
		AdminUsername:     "admin",
		AdminPassword:     "supersecretpass",
		SessionSecret:     "test-session-secret-key-at-least-32-chars-long",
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

	mux.HandleFunc("GET /admin/login", srv.HandleAdminLoginPage)
	mux.HandleFunc("POST /admin/login", srv.HandleAdminLoginSubmit)
	mux.HandleFunc("POST /admin/logout", srv.HandleAdminLogout)
	mux.HandleFunc("GET /admin", srv.RequireAdmin(srv.HandleAdminDashboard))
	mux.HandleFunc("GET /admin/{$}", srv.RequireAdmin(srv.HandleAdminDashboard))
	mux.HandleFunc("GET /admin/books", srv.RequireAdmin(srv.HandleAdminBooks))
	mux.HandleFunc("GET /admin/books/new", srv.RequireAdmin(srv.HandleAdminBookNewPage))
	mux.HandleFunc("POST /admin/books/new", srv.RequireAdmin(srv.HandleAdminBookCreate))
	mux.HandleFunc("GET /admin/books/{id}/edit", srv.RequireAdmin(srv.HandleAdminBookEditPage))
	mux.HandleFunc("POST /admin/books/{id}/edit", srv.RequireAdmin(srv.HandleAdminBookUpdate))
	mux.HandleFunc("POST /admin/books/{id}/upload-pdf", srv.RequireAdmin(srv.HandleAdminBookUploadPDF))
	mux.HandleFunc("POST /admin/books/{id}/delete", srv.RequireAdmin(srv.HandleAdminBookDelete))
	mux.HandleFunc("GET /admin/orders", srv.RequireAdmin(srv.HandleAdminOrders))
	mux.HandleFunc("POST /admin/orders/{id}/resend", srv.RequireAdmin(srv.HandleAdminOrderResend))
	mux.HandleFunc("POST /admin/tokens/{id}/revoke", srv.RequireAdmin(srv.HandleAdminTokenRevoke))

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

	bundle, err := db.GetProductBySlug(ctx, srv.DB, "web-development-fundamentals-5-in-1-edition")
	if err != nil {
		t.Fatalf("get bundle: %v", err)
	}
	if bundle.PriceKobo != 2250000 || bundle.FilePath != "web-development-fundamentals-5-in-1-edition.pdf" || !bundle.IsBundle {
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
	form.Set("product_slug", "javascript-for-web-development")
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

	bundle, err := db.GetProductBySlug(ctx, srv.DB, "web-development-fundamentals-5-in-1-edition")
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

	// 3. Valid webhook -> 200, order paid, 1 combined download token minted for web-development-fundamentals-5-in-1-edition.pdf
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
	if tokenCount != 1 {
		t.Fatalf("expected 1 combined token for bundle, got %d", tokenCount)
	}

	links, err := db.ListLatestDownloadLinksForOrder(ctx, srv.DB, "ord_1", srv.Config.AppURL)
	if err != nil {
		t.Fatalf("list links: %v", err)
	}
	if len(links) != 1 || links[0].ProductSlug != "web-development-fundamentals-5-in-1-edition" {
		t.Fatalf("expected single link for web-development-fundamentals-5-in-1-edition, got %+v", links)
	}
	if links[0].MaxDownloads != 5 {
		t.Fatalf("expected max_downloads=5, got %d", links[0].MaxDownloads)
	}
	if time.Until(links[0].ExpiresAt) < 47*time.Hour {
		t.Fatalf("expected ~48h expiry, got %v", links[0].ExpiresAt)
	}

	// Verify the combined bundle PDF downloads cleanly via that 1 token.
	bundlePDF := []byte("%PDF-1.7\n%Combined 5-book bundle\n")
	if err := os.WriteFile(filepath.Join(srv.Config.PrivateBooksDir, "web-development-fundamentals-5-in-1-edition.pdf"), bundlePDF, 0o600); err != nil {
		t.Fatalf("write bundle pdf: %v", err)
	}
	dlReq := httptest.NewRequest(http.MethodGet, "/downloads/"+links[0].Token, nil)
	dlRec := httptest.NewRecorder()
	mux.ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusOK || !bytes.Equal(dlRec.Body.Bytes(), bundlePDF) {
		t.Fatalf("expected 200 downloading combined bundle PDF, got %d", dlRec.Code)
	}

	// 4. Duplicate webhook -> 200 idempotent, still 1 token
	if rec := makeWebhook(bundle.PriceKobo, "VALID"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for duplicate webhook, got %d", rec.Code)
	}
	if err := srv.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM download_tokens WHERE order_id = 'ord_1'`).Scan(&tokenCount); err != nil {
		t.Fatalf("recount tokens: %v", err)
	}
	if tokenCount != 1 {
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
	if err := os.WriteFile(filepath.Join(srv.Config.PrivateBooksDir, "html-for-beginners.pdf"), pdfBytes, 0o600); err != nil {
		t.Fatalf("write test pdf: %v", err)
	}

	book, err := db.GetProductBySlug(ctx, srv.DB, "html-for-beginners")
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

	book, _ := db.GetProductBySlug(ctx, srv.DB, "general-python-for-programming")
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
	for _, want := range []string{"/static/css/app.css?v=6", "/static/js/nav.js", "fixed top-0 left-0 right-0 z-40 transition-colors duration-200 bg-transparent border-b border-white/10", "One-time payment", "5-Book Bundle", "Recover Link", "AUTHOR NOTE", "github.com/ch4os-null", "Ogbomoso, NG", "support@devmanuals.com", "Instant PDF Delivery | Built with Go", "DRM-free PDFs", "min-h-screen w-full flex items-center overflow-hidden pt-20", "hero-dev.jpg", "from-slate-950/90 via-slate-950/70 to-slate-950/35", "ring-emerald-300/70", "line-clamp-2", "Dev</span><span", "Read better.", "Build better.", "SAVE ₦10,000", "5-in-1 Combined Complete Edition", "// THE CATALOG", "For developers who learn by building."} {
		if !strings.Contains(homeBody, want) {
			t.Fatalf("home page missing %q", want)
		}
	}
	if strings.Contains(homeBody, ">Tracks</a>") {
		t.Fatalf("home navbar should not contain redundant Tracks link")
	}
	if strings.Contains(homeBody, "THE STACK") {
		t.Fatalf("home page should not contain removed THE STACK caption")
	}

	// Resend page helper text
	resendRec := httptest.NewRecorder()
	mux.ServeHTTP(resendRec, httptest.NewRequest(http.MethodGet, "/resend-link", nil))
	if resendRec.Code != http.StatusOK || !strings.Contains(resendRec.Body.String(), "Paystack payment receipt email") {
		t.Fatalf("resend page missing Paystack receipt helper note")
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
	if strings.Contains(filterBody, "HTML for Beginners") || strings.Contains(filterBody, "5-in-1 Combined Complete Edition") {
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
	bundleIdx := strings.Index(sortBody, "5-in-1 Combined Complete Edition")
	if htmlIdx < 0 || bundleIdx < 0 || htmlIdx > bundleIdx {
		t.Fatalf("price_asc sort should place HTML (₦5,000) before bundle (₦22,500)")
	}

	// Book detail
	bookRec := httptest.NewRecorder()
	mux.ServeHTTP(bookRec, httptest.NewRequest(http.MethodGet, "/books/javascript-for-web-development", nil))
	bookBody := bookRec.Body.String()
	if bookRec.Code != http.StatusOK || !strings.Contains(bookBody, `hx-post="/checkout/initialize"`) {
		t.Fatalf("book page missing HTMX checkout form (status %d)", bookRec.Code)
	}
	for _, want := range []string{"// TABLE OF CONTENTS", "07. ES Modules, Debugging, and Practical Browser State", "// ABOUT THE AUTHOR", "Ibrahim Atoyebi", "LAUTECH", "View Bundle", "lg:self-start"} {
		if !strings.Contains(bookBody, want) {
			t.Fatalf("book page missing %q", want)
		}
	}

	// Pending polling
	book, _ := db.GetProductBySlug(ctx, srv.DB, "css-for-beginners")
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

func loginAsAdmin(t *testing.T, mux *http.ServeMux) *http.Cookie {
	t.Helper()
	form := url.Values{
		"username": {"admin"},
		"password": {"supersecretpass"},
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin" {
		t.Fatalf("expected login redirect to /admin, got %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == adminSessionCookieName {
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
				t.Fatalf("expected HttpOnly SameSite=Lax cookie, got HttpOnly=%v SameSite=%v", c.HttpOnly, c.SameSite)
			}
			return c
		}
	}
	t.Fatal("missing admin session cookie after login")
	return nil
}

func TestAdminAuthAndDashboard(t *testing.T) {
	_, mux := newTestServer(t, "https://api.paystack.co")

	// Unauthenticated access redirects to /admin/login.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/login" {
		t.Fatalf("expected redirect to /admin/login, got %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Wrong credentials rejected with 401.
	badForm := url.Values{"username": {"admin"}, "password": {"wrong"}}
	badReq := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(badForm.Encode()))
	badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad admin password, got %d", badRec.Code)
	}

	// Successful login and dashboard render.
	cookie := loginAsAdmin(t, mux)
	dashReq := httptest.NewRequest(http.MethodGet, "/admin", nil)
	dashReq.AddCookie(cookie)
	dashRec := httptest.NewRecorder()
	mux.ServeHTTP(dashRec, dashReq)
	if dashRec.Code != http.StatusOK || !strings.Contains(dashRec.Body.String(), "Total Revenue") {
		t.Fatalf("expected 200 admin dashboard, got %d", dashRec.Code)
	}
}

func TestAdminBookCreateEditPriceAndDelete(t *testing.T) {
	srv, mux := newTestServer(t, "https://api.paystack.co")
	ctx := context.Background()
	cookie := loginAsAdmin(t, mux)

	// Create new book with price in Naira (9500 -> 950000 kobo) and blank page_count (NULL).
	createForm := url.Values{
		"title":       {"Go for Beginners"},
		"slug":        {"go-beginners"},
		"subtitle":    {"Fast, reliable backend services with Go."},
		"description": {"A practical guide to Go stdlib, concurrency, and HTTP APIs."},
		"price_naira": {"9500"},
		"page_count":  {""},
		"is_active":   {"on"},
	}
	createReq := httptest.NewRequest(http.MethodPost, "/admin/books/new", strings.NewReader(createForm.Encode()))
	createReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	createReq.AddCookie(cookie)
	createRec := httptest.NewRecorder()
	mux.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect after create, got %d: %s", createRec.Code, createRec.Body.String())
	}

	created, err := db.GetProductBySlug(ctx, srv.DB, "go-beginners")
	if err != nil {
		t.Fatalf("GetProductBySlug created book: %v", err)
	}
	if created.PriceKobo != 950000 {
		t.Fatalf("expected 950000 kobo, got %d", created.PriceKobo)
	}
	if created.PageCount != nil {
		t.Fatalf("expected nil PageCount, got %v", *created.PageCount)
	}

	// Edit price to 12000 Naira (1200000 kobo).
	editForm := url.Values{
		"title":       {"Go for Beginners (2nd Ed)"},
		"subtitle":    {"Fast, reliable backend services with Go."},
		"description": {"Updated edition."},
		"price_naira": {"12000"},
		"page_count":  {""},
		"is_active":   {"on"},
	}
	editReq := httptest.NewRequest(http.MethodPost, "/admin/books/"+created.ID+"/edit", strings.NewReader(editForm.Encode()))
	editReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	editReq.AddCookie(cookie)
	editRec := httptest.NewRecorder()
	mux.ServeHTTP(editRec, editReq)
	if editRec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect after edit, got %d", editRec.Code)
	}

	updated, err := db.GetProductByID(ctx, srv.DB, created.ID)
	if err != nil {
		t.Fatalf("GetProductByID updated: %v", err)
	}
	if updated.PriceKobo != 1200000 || updated.Title != "Go for Beginners (2nd Ed)" {
		t.Fatalf("unexpected updated product: %+v", updated)
	}

	// Hard-delete book with 0 orders.
	delReq := httptest.NewRequest(http.MethodPost, "/admin/books/"+created.ID+"/delete", nil)
	delReq.AddCookie(cookie)
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect after delete, got %d", delRec.Code)
	}
	if _, err := db.GetProductByID(ctx, srv.DB, created.ID); !strings.Contains(err.Error(), "no rows") {
		t.Fatalf("expected deleted product to be gone, got err=%v", err)
	}

	// Soft-delete (archive) product that has an existing order.
	htmlBook, _ := db.GetProductBySlug(ctx, srv.DB, "html-for-beginners")
	_, _ = srv.DB.ExecContext(ctx, `
		INSERT INTO orders (id, paystack_reference, product_id, buyer_name, buyer_email, amount_kobo, status)
		VALUES ('ord_keep', 'DM-KEEP1', ?, 'Buyer', 'buyer@example.com', ?, 'paid')
	`, htmlBook.ID, htmlBook.PriceKobo)

	archReq := httptest.NewRequest(http.MethodPost, "/admin/books/"+htmlBook.ID+"/delete", nil)
	archReq.AddCookie(cookie)
	archRec := httptest.NewRecorder()
	mux.ServeHTTP(archRec, archReq)
	if archRec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect after archive, got %d", archRec.Code)
	}
	archived, err := db.GetProductByID(ctx, srv.DB, htmlBook.ID)
	if err != nil || archived.IsActive {
		t.Fatalf("expected product archived (is_active=false), got %+v err=%v", archived, err)
	}
}

func TestAdminPDFUploadAndTokenRevoke(t *testing.T) {
	srv, mux := newTestServer(t, "https://api.paystack.co")
	ctx := context.Background()
	cookie := loginAsAdmin(t, mux)

	book, _ := db.GetProductBySlug(ctx, srv.DB, "css-for-beginners")

	upload := func(content []byte) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, err := mw.CreateFormFile("pdf", "../../evil.pdf")
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		_, _ = fw.Write(content)
		_ = mw.Close()

		req := httptest.NewRequest(http.MethodPost, "/admin/books/"+book.ID+"/upload-pdf", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Reject non-PDF payload.
	badRec := upload([]byte("NOT A PDF FILE"))
	if !strings.Contains(badRec.Header().Get("Location"), "error=") {
		t.Fatalf("expected error redirect for non-PDF upload, got %q", badRec.Header().Get("Location"))
	}

	// Accept valid PDF payload with %PDF- magic bytes.
	validPDF := []byte("%PDF-1.7\n%Admin uploaded content\n")
	goodRec := upload(validPDF)
	if !strings.Contains(goodRec.Header().Get("Location"), "notice=") {
		t.Fatalf("expected notice redirect for valid PDF upload, got %q", goodRec.Header().Get("Location"))
	}
	saved, err := os.ReadFile(filepath.Join(srv.Config.PrivateBooksDir, "css-for-beginners.pdf"))
	if err != nil || !bytes.Equal(saved, validPDF) {
		t.Fatalf("expected saved pdf matching upload, err=%v", err)
	}

	// Verify combined bundle PDF upload also works and appears on /admin/books.
	bundle, _ := db.GetProductBySlug(ctx, srv.DB, "web-development-fundamentals-5-in-1-edition")
	var bBuf bytes.Buffer
	bMW := multipart.NewWriter(&bBuf)
	bFW, err := bMW.CreateFormFile("pdf", "bundle.pdf")
	if err != nil {
		t.Fatalf("CreateFormFile bundle: %v", err)
	}
	bundlePDF := []byte("%PDF-1.7\n%Combined bundle admin upload\n")
	_, _ = bFW.Write(bundlePDF)
	_ = bMW.Close()
	bReq := httptest.NewRequest(http.MethodPost, "/admin/books/"+bundle.ID+"/upload-pdf", &bBuf)
	bReq.Header.Set("Content-Type", bMW.FormDataContentType())
	bReq.AddCookie(cookie)
	bRec := httptest.NewRecorder()
	mux.ServeHTTP(bRec, bReq)
	if !strings.Contains(bRec.Header().Get("Location"), "notice=") {
		t.Fatalf("expected notice redirect for bundle PDF upload, got %q", bRec.Header().Get("Location"))
	}
	savedBundle, err := os.ReadFile(filepath.Join(srv.Config.PrivateBooksDir, "web-development-fundamentals-5-in-1-edition.pdf"))
	if err != nil || !bytes.Equal(savedBundle, bundlePDF) {
		t.Fatalf("expected saved bundle pdf matching upload, err=%v", err)
	}
	booksReq := httptest.NewRequest(http.MethodGet, "/admin/books", nil)
	booksReq.AddCookie(cookie)
	booksRec := httptest.NewRecorder()
	mux.ServeHTTP(booksRec, booksReq)
	if !strings.Contains(booksRec.Body.String(), "web-development-fundamentals-5-in-1-edition.pdf") {
		t.Fatalf("expected /admin/books to display web-development-fundamentals-5-in-1-edition.pdf")
	}

	// Token revoke immediately expires download link.
	_, _ = srv.DB.ExecContext(ctx, `
		INSERT INTO orders (id, paystack_reference, product_id, buyer_name, buyer_email, amount_kobo, status)
		VALUES ('ord_rev', 'DM-REV1', ?, 'Buyer', 'buyer@example.com', ?, 'paid')
	`, book.ID, book.PriceKobo)
	_, _ = srv.DB.ExecContext(ctx, `
		INSERT INTO download_tokens (id, order_id, product_id, token, max_downloads, download_count, expires_at)
		VALUES ('tok_rev', 'ord_rev', ?, 'rev-tok-999', 5, 0, ?)
	`, book.ID, time.Now().UTC().Add(24*time.Hour).Format(time.RFC3339))

	revReq := httptest.NewRequest(http.MethodPost, "/admin/tokens/tok_rev/revoke", nil)
	revReq.AddCookie(cookie)
	revRec := httptest.NewRecorder()
	mux.ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect after revoke, got %d", revRec.Code)
	}

	dlRec := httptest.NewRecorder()
	mux.ServeHTTP(dlRec, httptest.NewRequest(http.MethodGet, "/downloads/rev-tok-999", nil))
	if dlRec.Code != http.StatusGone {
		t.Fatalf("expected 410 Gone for revoked token, got %d", dlRec.Code)
	}
}

func TestNullPageCountHidden(t *testing.T) {
	srv, mux := newTestServer(t, "https://api.paystack.co")
	ctx := context.Background()

	products, err := db.ListActiveProducts(ctx, srv.DB)
	if err != nil {
		t.Fatalf("ListActiveProducts: %v", err)
	}
	for _, p := range products {
		if p.PageCount != nil {
			t.Fatalf("expected seeded product %s to have nil PageCount, got %d", p.Slug, *p.PageCount)
		}
	}

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/books/javascript-for-web-development", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("book page expected 200, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), " pages<") {
		t.Fatalf("expected page count hidden when NULL, found 'pages' label in output")
	}
}

func TestSecurityHeaders(t *testing.T) {
	srv, mux := newTestServer(t, "https://api.paystack.co")
	srv.Config.AppURL = "https://manuals.devmanuals.dev"

	handler := srv.SecurityHeaders(mux)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	for header, wantSub := range map[string]string{
		"Content-Security-Policy":   "script-src 'self' https://unpkg.com",
		"X-Content-Type-Options":    "nosniff",
		"X-Frame-Options":           "DENY",
		"Referrer-Policy":           "strict-origin-when-cross-origin",
		"Permissions-Policy":        "camera=()",
		"Strict-Transport-Security": "max-age=31536000",
	} {
		got := rec.Header().Get(header)
		if !strings.Contains(got, wantSub) {
			t.Fatalf("header %s=%q missing %q", header, got, wantSub)
		}
	}

	adminRec := httptest.NewRecorder()
	handler.ServeHTTP(adminRec, httptest.NewRequest(http.MethodGet, "/admin/login", nil))
	if !strings.Contains(adminRec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("expected Cache-Control: no-store on /admin/login, got %q", adminRec.Header().Get("Cache-Control"))
	}
}

func TestCSRFProtection(t *testing.T) {
	srv, mux := newTestServer(t, "https://api.paystack.co")
	handler := srv.CSRFProtect(mux)

	// Cross-origin Origin -> 403
	req1 := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader("username=a&password=b"))
	req1.Host = "manuals.devmanuals.dev"
	req1.Header.Set("Origin", "https://evil.example")
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin Origin, got %d", rec1.Code)
	}

	// Origin: null -> 403
	req2 := httptest.NewRequest(http.MethodPost, "/checkout/initialize", nil)
	req2.Host = "manuals.devmanuals.dev"
	req2.Header.Set("Origin", "null")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Origin: null, got %d", rec2.Code)
	}

	// Sec-Fetch-Site: cross-site -> 403
	req3 := httptest.NewRequest(http.MethodPost, "/resend-link", nil)
	req3.Host = "manuals.devmanuals.dev"
	req3.Header.Set("Sec-Fetch-Site", "cross-site")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Sec-Fetch-Site: cross-site, got %d", rec3.Code)
	}

	// Cross-origin Referer -> 403
	req4 := httptest.NewRequest(http.MethodPost, "/admin/login", nil)
	req4.Host = "manuals.devmanuals.dev"
	req4.Header.Set("Referer", "https://evil.example/attack.html")
	rec4 := httptest.NewRecorder()
	handler.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin Referer, got %d", rec4.Code)
	}

	// Same-origin Origin -> passes CSRF (reaches handler -> 401 bad creds)
	req5 := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader("username=admin&password=wrong"))
	req5.Host = "localhost:8080"
	req5.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req5.Header.Set("Origin", "http://localhost:8080")
	rec5 := httptest.NewRecorder()
	handler.ServeHTTP(rec5, req5)
	if rec5.Code != http.StatusUnauthorized {
		t.Fatalf("expected same-origin request to pass CSRF and reach login handler (401), got %d", rec5.Code)
	}

	// Webhook excluded from CSRF (fails HMAC with 401, not 403)
	req6 := httptest.NewRequest(http.MethodPost, "/webhooks/paystack", strings.NewReader(`{}`))
	req6.Header.Set("Origin", "https://api.paystack.co")
	rec6 := httptest.NewRecorder()
	handler.ServeHTTP(rec6, req6)
	if rec6.Code != http.StatusUnauthorized {
		t.Fatalf("expected webhook to bypass CSRF and fail HMAC (401), got %d", rec6.Code)
	}
}

func TestRateLimiterAndClientIP(t *testing.T) {
	rl := NewRateLimiter(2, time.Minute)
	h := rl.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	for i := 1; i <= 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/admin/login", nil)
		req.RemoteAddr = "203.0.113.10:12345"
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d expected 200, got %d", i, rec.Code)
		}
	}

	// Third request from same IP -> 429
	req3 := httptest.NewRequest(http.MethodPost, "/admin/login", nil)
	req3.RemoteAddr = "203.0.113.10:12345"
	req3.Header.Set("X-Forwarded-For", "198.51.100.99") // Must be ignored for non-loopback peer
	rec3 := httptest.NewRecorder()
	h(rec3, req3)
	if rec3.Code != http.StatusTooManyRequests || rec3.Header().Get("Retry-After") != "60" {
		t.Fatalf("expected 429 with Retry-After: 60, got %d header=%q", rec3.Code, rec3.Header().Get("Retry-After"))
	}

	// Loopback peer (Caddy) trusts X-Forwarded-For
	loopReq := httptest.NewRequest(http.MethodGet, "/", nil)
	loopReq.RemoteAddr = "127.0.0.1:54321"
	loopReq.Header.Set("X-Forwarded-For", "198.51.100.42, 10.0.0.1")
	if got := clientIP(loopReq); got != "198.51.100.42" {
		t.Fatalf("expected loopback clientIP to honor XFF, got %q", got)
	}
}

func TestProductionConfigRejectsWeakSecrets(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("PAYSTACK_SECRET_KEY", "sk_live_real_key_value_123456")
	t.Setenv("ADMIN_USERNAME", "owner")
	t.Setenv("ADMIN_PASSWORD", "change_me_to_a_strong_password")
	t.Setenv("SESSION_SECRET", "a-very-long-random-production-session-secret-1234567890")
	if _, err := config.Load(); err == nil {
		t.Fatalf("expected production config to reject placeholder ADMIN_PASSWORD")
	}

	t.Setenv("ADMIN_PASSWORD", "Str0ng!Pass#2026")
	t.Setenv("SESSION_SECRET", "short-secret")
	if _, err := config.Load(); err == nil {
		t.Fatalf("expected production config to reject short SESSION_SECRET")
	}

	t.Setenv("SESSION_SECRET", "0123456789abcdef0123456789abcdef0123456789abcdef")
	if _, err := config.Load(); err != nil {
		t.Fatalf("expected valid production config to load cleanly, got %v", err)
	}
}

func TestLegacySlugMigration(t *testing.T) {
	srv, _ := newTestServer(t, "https://api.paystack.co")
	ctx := context.Background()

	// Simulate an existing database row still carrying legacy slugs and filenames.
	_, err := srv.DB.ExecContext(ctx, `
		UPDATE products
		SET slug = 'javascript-beginners', title = 'JavaScript for Beginners', file_path = 'javascript-beginners.pdf'
		WHERE id = 'prod-javascript-beginners'
	`)
	if err != nil {
		t.Fatalf("set legacy slug: %v", err)
	}

	if err := db.Seed(ctx, srv.DB); err != nil {
		t.Fatalf("re-run seed migration: %v", err)
	}

	products, err := db.ListActiveProducts(ctx, srv.DB)
	if err != nil {
		t.Fatalf("list products: %v", err)
	}
	if len(products) != 8 {
		t.Fatalf("expected exactly 8 products after migration (no duplicates), got %d", len(products))
	}

	js, err := db.GetProductBySlug(ctx, srv.DB, "javascript-for-web-development")
	if err != nil {
		t.Fatalf("expected migrated JS slug, err=%v", err)
	}
	if js.Title != "JavaScript for Web Development" || js.FilePath != "javascript-for-web-development.pdf" {
		t.Fatalf("unexpected migrated JS product: %+v", js)
	}
}
