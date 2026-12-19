package handlers

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/a-h/templ"

	"devmanuals/internal/config"
	"devmanuals/internal/services"
)

const contentSecurityPolicy = "default-src 'self'; " +
	"script-src 'self' https://unpkg.com; " +
	"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; " +
	"font-src 'self' https://fonts.gstatic.com; " +
	"img-src 'self' data:; " +
	"connect-src 'self'; " +
	"form-action 'self' https://checkout.paystack.com; " +
	"frame-ancestors 'none'; " +
	"base-uri 'self'; " +
	"object-src 'none'"

// Server holds shared application dependencies for HTTP handlers.
type Server struct {
	Config   *config.Config
	DB       *sql.DB
	Paystack *services.PaystackClient
	Email    *services.EmailService
	Logger   *slog.Logger
}

// NewServer creates a Server wired with its dependencies.
func NewServer(cfg *config.Config, sqlDB *sql.DB, paystack *services.PaystackClient, email *services.EmailService, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		Config:   cfg,
		DB:       sqlDB,
		Paystack: paystack,
		Email:    email,
		Logger:   logger,
	}
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, c templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := c.Render(r.Context(), w); err != nil {
		s.Logger.Error("render template failed", "path", r.URL.Path, "error", err)
	}
}

func isHTMX(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("HX-Request"), "true")
}

// generateID creates a compact random identifier with a readable prefix.
func generateID(prefix string) (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read crypto/rand: %w", err)
	}
	return fmt.Sprintf("%s_%s", prefix, hex.EncodeToString(b)), nil
}

// generateReference creates a unique Paystack reference formatted as "DM-<HEX>".
func generateReference() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read crypto/rand: %w", err)
	}
	return "DM-" + strings.ToUpper(hex.EncodeToString(b)), nil
}

// generateDownloadToken returns a 48-byte cryptographically random URL-safe token.
func generateDownloadToken() (string, error) {
	b := make([]byte, 48)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read crypto/rand: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// SecurityHeaders adds strict default HTTP security headers (including CSP, Permissions-Policy,
// HSTS on HTTPS deployments, and no-store caching on admin routes).
func (s *Server) SecurityHeaders(next http.Handler) http.Handler {
	isHTTPS := s.Config != nil && s.Config.IsHTTPS()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(self), usb=()")
		if isHTTPS {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains; preload")
		}
		if strings.HasPrefix(r.URL.Path, "/admin") {
			h.Set("Cache-Control", "no-store, no-cache, must-revalidate, private")
			h.Set("Pragma", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

// RequestLogger logs concise structured HTTP request metrics.
func (s *Server) RequestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/static/") {
			next.ServeHTTP(w, r)
			return
		}
		rw := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, r)
		s.Logger.Info("http request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rw.status,
			"htmx", isHTMX(r),
		)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}
