# DevManuals Security Audit Report

Date: 2026-12-19
Scope: Full frontend and backend audit across Go HTTP handlers, middleware, SQLite data layer, Paystack checkout/webhooks, admin session authentication, PDF upload/download handling, Templ/HTMX templates, configuration, and Go module dependencies.

## Executive Summary

No critical SQL injection, XSS, command injection, or known dependency vulnerabilities were found. Eight hardening gaps (2 High, 3 Medium, 3 Low) were identified and remediated in code, and automated tests were added to verify the new defenses.

Dependency scan via `govulncheck ./...` returned: **No vulnerabilities found.**

## Findings and Remediations

### 1. Missing CSRF Protection on State-Changing Endpoints
- **Severity:** High
- **Affected Files:** `internal/handlers/security.go`, `cmd/server/main.go`
- **Issue:** State-changing POST routes (`/admin/*`, `/checkout/initialize`, `/resend-link`) relied solely on `SameSite=Lax` cookies without explicit origin verification. Cross-site form submissions or spoofed origins could attempt unauthorized POST actions.
- **Resolution:** Added `CSRFProtect` middleware enforcing `Sec-Fetch-Site` (rejecting `cross-site`), `Origin` (rejecting `null` and mismatched hosts), and `Referer` fallback verification against `r.Host` and `APP_URL`. `/webhooks/paystack` is explicitly excluded because it authenticates server-to-server requests with HMAC-SHA512.
- **Verification:** Covered by `TestCSRFProtection` in `internal/handlers/handlers_test.go`.

### 2. Missing Rate Limiting and Brute-Force Protection
- **Severity:** High
- **Affected Files:** `internal/handlers/security.go`, `cmd/server/main.go`
- **Issue:** `/admin/login`, `/checkout/initialize`, `/resend-link`, and `/downloads/{token}` had no per-IP throttling, leaving them exposed to password brute-forcing, Paystack API abuse, email flooding, and token probing.
- **Resolution:** Added a thread-safe in-memory `RateLimiter` with periodic eviction of expired buckets and applied per-route limits:
  - `POST /admin/login`: 10 requests/minute/IP
  - `POST /checkout/initialize`: 15 requests/minute/IP
  - `POST /resend-link`: 8 requests/minute/IP
  - `GET /downloads/{token}`: 30 requests/minute/IP
  - Exceeding the limit returns `429 Too Many Requests` with `Retry-After: 60`. Proxy headers (`X-Real-IP`, `X-Forwarded-For`) are trusted only when the direct peer IP is loopback (Caddy on the same VPS).
- **Verification:** Covered by `TestRateLimiterAndClientIP` in `internal/handlers/handlers_test.go`.

### 3. Incomplete HTTP Security Headers and Missing CSP / HSTS
- **Severity:** Medium
- **Affected Files:** `internal/handlers/helpers.go`, `cmd/server/main.go`, `internal/views/layout.templ`
- **Issue:** Responses set `X-Content-Type-Options`, `X-Frame-Options`, and `Referrer-Policy`, but lacked `Content-Security-Policy`, `Permissions-Policy`, app-level `Strict-Transport-Security` (when running on HTTPS), and `Cache-Control: no-store` on `/admin/*` responses.
- **Resolution:** Converted `SecurityHeaders` to a server method adding:
  - Strict `Content-Security-Policy` allowing only `'self'`, `https://unpkg.com` (HTMX with SRI hash), Google Fonts, `data:` images, and `form-action 'self' https://checkout.paystack.com` (no `'unsafe-inline'` or `'unsafe-eval'` in `script-src`).
  - `Permissions-Policy: camera=(), microphone=(), geolocation=(), payment=(self), usb=()`
  - `Strict-Transport-Security: max-age=31536000; includeSubDomains; preload` when `APP_URL` uses `https://`
  - `Cache-Control: no-store, no-cache, must-revalidate, private` and `Pragma: no-cache` on `/admin/*` routes.
  - Replaced inline JS mobile menu need with a pure HTML/CSS `<details>` menu in `layout.templ` to keep `script-src` strict.
- **Verification:** Covered by `TestSecurityHeaders` in `internal/handlers/handlers_test.go`.

### 4. Unbounded Form Request Bodies and Oversized PDF Upload Limit
- **Severity:** Medium
- **Affected Files:** `internal/handlers/admin.go`, `internal/handlers/checkout.go`
- **Issue:** Standard HTML form POST endpoints called `r.ParseForm()` without wrapping `r.Body` in `http.MaxBytesReader`, and PDF upload accepted up to 100 MB per request.
- **Resolution:** Applied `http.MaxBytesReader(w, r.Body, 1<<20)` (1 MiB) before `r.ParseForm()` on `/admin/login`, `/admin/books/new`, `/admin/books/{id}/edit`, `/checkout/initialize`, and `/resend-link`. Lowered `maxPDFUploadBytes` on `/admin/books/{id}/upload-pdf` from 100 MiB to 50 MiB.

### 5. Production Config Ignored `APP_ENV` and Accepted Weak Placeholder Secrets
- **Severity:** Medium
- **Affected Files:** `internal/config/config.go`
- **Issue:** Production checks only inspected `ENV` (not `APP_ENV`) and accepted short or placeholder values like `change_me_to_a_strong_password` for `ADMIN_PASSWORD` or `replace_with_your` for `PAYSTACK_SECRET_KEY`.
- **Resolution:** Read `APP_ENV` with fallback to `ENV`. In production mode, reject placeholder/weak `PAYSTACK_SECRET_KEY`, require `ADMIN_PASSWORD` length >= 12 (non-default/non-placeholder), and require `SESSION_SECRET` length >= 32 (non-default/non-placeholder).
- **Verification:** Covered by `TestProductionConfigRejectsWeakSecrets` in `internal/handlers/handlers_test.go`.

### 6. Missing Symlink Guard on PDF Upload Overwrite
- **Severity:** Low
- **Affected Files:** `internal/handlers/admin.go`
- **Issue:** While `/downloads/{token}` checked symlink escapes via `ensureWithinBase`, `HandleAdminBookUploadPDF` only ran lexical checks before renaming over an existing destination path.
- **Resolution:** Added an `os.Lstat` plus `ensureWithinBase` check before atomic rename when overwriting an existing destination file inside `PRIVATE_BOOKS_DIR`.

### 7. Non-HTTPS Paystack Redirect Allowed in Production
- **Severity:** Low
- **Affected Files:** `internal/handlers/checkout.go`
- **Issue:** `PaystackClient.InitializeTransaction` accepted both `http://` and `https://` `authorization_url` schemes (needed for local `httptest` mock servers).
- **Resolution:** Added a production check in `HandleCheckoutInitialize` rejecting any non-HTTPS `authorization_url` when `APP_ENV` / `ENV` is production.

### 8. Minor Code Hygiene in Admin Order Resend Scan
- **Severity:** Low
- **Affected Files:** `internal/handlers/admin.go`
- **Issue:** `HandleAdminOrderResend` passed an inline `&sql.NullInt64{}` composite literal to `rows.Scan`.
- **Resolution:** Replaced with an explicit named local variable `var pageCount sql.NullInt64`.

## Verified Security Controls Checklist

- [x] **SQL Injection:** 100% of queries across `internal/db/` and `internal/handlers/` use parameterized `?` placeholders; zero dynamic SQL string concatenation.
- [x] **XSS / Template Safety:** Zero `templ.Raw` usages; all rendered HTML fields use Templ auto-escaping. Transactional emails in `internal/services/email.go` escape all dynamic content with `html.EscapeString`.
- [x] **Server-Side Pricing:** `POST /checkout/initialize` ignores client-supplied amounts and always reads `price_kobo` (integer) directly from SQLite.
- [x] **Paystack Webhook Security:** `POST /webhooks/paystack` caps body at 2 MiB, verifies `x-paystack-signature` using HMAC-SHA512 + `hmac.Equal`, enforces idempotency inside a SQLite transaction, and checks `amount >= order.amount_kobo` and `NGN` currency.
- [x] **Admin Authentication & Sessions:** Credentials hashed to fixed length (SHA-256) and compared with `crypto/subtle.ConstantTimeCompare`; session cookies signed with HMAC-SHA256, include expiration timestamp inside the signed payload, and set `HttpOnly`, `SameSite=Lax`, and `Secure` on HTTPS.
- [x] **CSRF Protection:** `Sec-Fetch-Site`, `Origin`, and `Referer` checks active on all state-changing endpoints except HMAC-verified webhooks.
- [x] **Rate Limiting:** In-memory per-IP limiters active on `/admin/login`, `/checkout/initialize`, `/resend-link`, and `/downloads/{token}` with safe loopback-only proxy IP extraction.
- [x] **File Upload & Download Security:** Uploads validate `%PDF-` magic bytes, sanitize filenames, enforce 50 MiB limit, check symlink containment, and write atomically into `PRIVATE_BOOKS_DIR` (never mounted under `/static/`). Downloads enforce expiry, atomic `download_count < max_downloads` increment, path traversal/symlink checks, `Content-Disposition: attachment`, `Cache-Control: no-store`, and `X-Content-Type-Options: nosniff`.
- [x] **Server Timeouts:** `http.Server` sets `ReadHeaderTimeout: 10s`, `ReadTimeout: 15s`, `WriteTimeout: 60s`, and `IdleTimeout: 60s`.
- [x] **Privacy / Enumeration Protection:** `POST /resend-link` always returns the same generic confirmation message whether or not an order matches.
- [x] **HTMX Integrity:** Loaded from `unpkg.com` with pinned version (`2.0.4`) and SHA-384 Subresource Integrity (`integrity` + `crossorigin="anonymous"`).
- [x] **Dependencies:** Verified via `go list -m all` and `govulncheck ./...` (`No vulnerabilities found.`).
- [x] **Secrets Hygiene:** `.gitignore` excludes `.env`, `*.db`, `/bin/`, and `private_books/*`.
