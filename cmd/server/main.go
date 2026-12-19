package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"devmanuals/internal/config"
	"devmanuals/internal/db"
	"devmanuals/internal/handlers"
	"devmanuals/internal/services"
)

func main() {
	seedOnly := flag.Bool("seed", false, "run database migrations and idempotent catalog seed, then exit")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	cfg, err := config.Load()
	if err != nil {
		logger.Error("load config failed", "error", err)
		os.Exit(1)
	}

	if cfg.IsProduction() {
		logger = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
			Level: slog.LevelInfo,
		}))
	}

	if err := os.MkdirAll(cfg.PrivateBooksDir, 0o750); err != nil {
		logger.Error("ensure PRIVATE_BOOKS_DIR failed", "path", cfg.PrivateBooksDir, "error", err)
		os.Exit(1)
	}

	sqlDB, err := db.Open(cfg.DatabasePath)
	if err != nil {
		logger.Error("open database failed", "path", cfg.DatabasePath, "error", err)
		os.Exit(1)
	}
	defer func() {
		if err := sqlDB.Close(); err != nil {
			logger.Error("close database failed", "error", err)
		}
	}()

	if err := db.Migrate(sqlDB); err != nil {
		logger.Error("migrate database failed", "error", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := db.Seed(ctx, sqlDB); err != nil {
		cancel()
		logger.Error("seed catalog failed", "error", err)
		os.Exit(1)
	}
	cancel()

	if *seedOnly {
		logger.Info("database migrated and seeded successfully")
		return
	}

	paystackClient := services.NewPaystackClient(cfg.PaystackSecretKey, cfg.PaystackBaseURL)
	emailService := services.NewEmailService(cfg.ResendAPIKey, cfg.ResendFromEmail, cfg.ResendBaseURL, logger)
	srv := handlers.NewServer(cfg, sqlDB, paystackClient, emailService, logger)

	mux := http.NewServeMux()

	// Static assets (CSS, SVG covers, images). private_books is NEVER mounted here.
	staticDir := filepath.Clean("static")
	fileServer := http.FileServer(http.Dir(staticDir))
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !cfg.IsProduction() {
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=86400")
		}
		fileServer.ServeHTTP(w, r)
	})))

	// Rate limiters for brute-force, Paystack abuse, email flooding, and token probing protection.
	loginLimiter := handlers.NewRateLimiter(10, time.Minute)
	checkoutLimiter := handlers.NewRateLimiter(15, time.Minute)
	resendLimiter := handlers.NewRateLimiter(8, time.Minute)
	downloadLimiter := handlers.NewRateLimiter(30, time.Minute)

	// Application routes (Go 1.22+ method + path pattern routing).
	mux.HandleFunc("GET /{$}", srv.HandleHome)
	mux.HandleFunc("GET /books/{slug}", srv.HandleBookDetail)
	mux.HandleFunc("POST /checkout/initialize", checkoutLimiter.Middleware(srv.HandleCheckoutInitialize))
	mux.HandleFunc("POST /webhooks/paystack", srv.HandlePaystackWebhook)
	mux.HandleFunc("GET /order/success", srv.HandleOrderSuccess)
	mux.HandleFunc("GET /order/status", srv.HandleOrderStatus)
	mux.HandleFunc("GET /resend-link", srv.HandleResendPage)
	mux.HandleFunc("POST /resend-link", resendLimiter.Middleware(srv.HandleResendSubmit))
	mux.HandleFunc("GET /downloads/{token}", downloadLimiter.Middleware(srv.HandleDownload))
	mux.HandleFunc("GET /health", srv.HandleHealth)

	// Admin authentication routes.
	mux.HandleFunc("GET /admin/login", srv.HandleAdminLoginPage)
	mux.HandleFunc("POST /admin/login", loginLimiter.Middleware(srv.HandleAdminLoginSubmit))
	mux.HandleFunc("POST /admin/logout", srv.HandleAdminLogout)

	// Protected admin dashboard routes.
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

	httpServer := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           srv.SecurityHeaders(srv.CSRFProtect(srv.RequestLogger(mux))),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      60 * time.Second, // Generous for streaming large PDF downloads
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("DevManuals server listening",
			"addr", httpServer.Addr,
			"env", cfg.Env,
			"app_url", cfg.AppURL,
			"db", cfg.DatabasePath,
			"private_books_dir", cfg.PrivateBooksDir,
			"paystack_configured", paystackClient.IsConfigured(),
			"resend_configured", cfg.ResendAPIKey != "",
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-stop:
		logger.Info("shutdown signal received", "signal", sig.String())
	case err := <-errCh:
		logger.Error("server error", "error", err)
		os.Exit(1)
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "error", err)
		os.Exit(1)
	}
	logger.Info("server stopped cleanly")
}
