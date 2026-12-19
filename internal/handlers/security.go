package handlers

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// rateBucket tracks requests for a single client IP inside a fixed time window.
type rateBucket struct {
	count   int
	resetAt time.Time
}

// RateLimiter provides lightweight, thread-safe in-memory IP rate limiting
// with periodic eviction of expired entries to prevent unbounded memory growth.
type RateLimiter struct {
	mu      sync.Mutex
	buckets map[string]rateBucket
	limit   int
	window  time.Duration
	lastGC  time.Time
}

// NewRateLimiter creates a limiter allowing limit requests per window per client IP.
func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	return &RateLimiter{
		buckets: make(map[string]rateBucket),
		limit:   limit,
		window:  window,
		lastGC:  time.Now().UTC(),
	}
}

// Allow reports whether key is permitted under the current rate limit window.
func (rl *RateLimiter) Allow(key string) bool {
	now := time.Now().UTC()

	rl.mu.Lock()
	defer rl.mu.Unlock()

	if now.Sub(rl.lastGC) > rl.window {
		for k, b := range rl.buckets {
			if now.After(b.resetAt) {
				delete(rl.buckets, k)
			}
		}
		rl.lastGC = now
	}

	b, exists := rl.buckets[key]
	if !exists || now.After(b.resetAt) {
		rl.buckets[key] = rateBucket{
			count:   1,
			resetAt: now.Add(rl.window),
		}
		return true
	}

	if b.count >= rl.limit {
		return false
	}

	b.count++
	rl.buckets[key] = b
	return true
}

// Middleware wraps an http.HandlerFunc with IP rate limiting.
func (rl *RateLimiter) Middleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		if !rl.Allow(ip) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "Too many requests. Please wait a minute and try again.", http.StatusTooManyRequests)
			return
		}
		next(w, r)
	}
}

// clientIP extracts the client IP safely. Proxy forwarding headers are only
// trusted when the direct peer is loopback (e.g. Caddy running locally on the VPS).
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peerIP := net.ParseIP(strings.TrimSpace(host))
	if peerIP != nil && peerIP.IsLoopback() {
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			if net.ParseIP(xri) != nil {
				return xri
			}
		}
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			first := strings.TrimSpace(parts[0])
			if net.ParseIP(first) != nil {
				return first
			}
		}
	}
	if host == "" {
		return "unknown"
	}
	return host
}

// CSRFProtect enforces strict same-origin checks using Sec-Fetch-Site, Origin,
// and Referer headers on all state-changing HTTP methods, excluding Paystack webhooks
// (which are authenticated via HMAC-SHA512 signature).
func (s *Server) CSRFProtect(next http.Handler) http.Handler {
	appHost := ""
	if u, err := url.Parse(s.Config.AppURL); err == nil {
		appHost = strings.ToLower(u.Host)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
			next.ServeHTTP(w, r)
			return
		}

		// Webhook requests are machine-to-machine and verified with HMAC-SHA512.
		if r.URL.Path == "/webhooks/paystack" {
			next.ServeHTTP(w, r)
			return
		}

		// Reject explicit cross-site browser requests.
		if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs == "cross-site" {
			s.Logger.Warn("blocked cross-site request via Sec-Fetch-Site", "path", r.URL.Path, "sec_fetch_site", sfs)
			http.Error(w, "Cross-site request blocked.", http.StatusForbidden)
			return
		}

		allowedHost := func(candidateHost string) bool {
			ch := strings.ToLower(strings.TrimSpace(candidateHost))
			if ch == "" {
				return false
			}
			reqHost := strings.ToLower(strings.TrimSpace(r.Host))
			if reqHost != "" && ch == reqHost {
				return true
			}
			if appHost != "" && ch == appHost {
				return true
			}
			return false
		}

		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			if strings.EqualFold(origin, "null") {
				s.Logger.Warn("blocked request with Origin: null", "path", r.URL.Path)
				http.Error(w, "Invalid request origin.", http.StatusForbidden)
				return
			}
			u, err := url.Parse(origin)
			if err != nil || !allowedHost(u.Host) {
				s.Logger.Warn("blocked cross-origin request", "path", r.URL.Path, "origin", origin)
				http.Error(w, "Invalid request origin.", http.StatusForbidden)
				return
			}
		} else if referer := strings.TrimSpace(r.Header.Get("Referer")); referer != "" {
			u, err := url.Parse(referer)
			if err != nil || !allowedHost(u.Host) {
				s.Logger.Warn("blocked cross-referer request", "path", r.URL.Path, "referer", referer)
				http.Error(w, "Invalid request referer.", http.StatusForbidden)
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}
