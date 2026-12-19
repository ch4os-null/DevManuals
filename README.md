# DevManuals

A security-first digital bookstore for focused PDF programming manuals built with **Go 1.22+**, **Templ**, **HTMX**, **Tailwind CSS**, and pure-Go **SQLite** (`modernc.org/sqlite`, WAL mode, zero CGO).

Designed for native single-binary deployment behind **Caddy** and **systemd** on a Linux VPS, with no Docker required.

## Features

- **Dark editorial storefront** highlighting the **Complete 5-Book Web & JavaScript Bundle** (saves ₦10,000 vs. buying separately) alongside all 7 individual manuals grouped into the **Web & JS Track** and **Python Track**.
- **Server-verified Paystack checkout**: prices are always looked up in SQLite (`price_kobo`, integer kobo). Frontend never supplies amounts or payment status.
- **HMAC SHA-512 webhook verification**: `POST /webhooks/paystack` validates `x-paystack-signature` with `hmac.Equal`, enforces idempotency inside a SQLite transaction, verifies `amount >= order.amount_kobo`, and mints 48-byte `crypto/rand` download tokens.
- **Live order confirmation polling**: `GET /order/success?reference=...` polls `GET /order/status?reference=...` every 2 seconds via HTMX while `pending`, then swaps in instant PDF download buttons as soon as `paid`.
- **Self-service link recovery**: `GET/POST /resend-link` issues fresh 24h tokens (max 3 downloads) for matching paid orders and always returns a generic confirmation message to prevent enumeration.
- **Protected PDF streaming**: `GET /downloads/{token}` verifies token validity, expiry, and download limit inside a transaction, blocks path traversal and symlink escapes strictly outside `PRIVATE_BOOKS_DIR`, increments `download_count`, and streams the PDF with `Cache-Control: no-store`.
- **Resend transactional email** with automatic stdout/console fallback when `RESEND_API_KEY` is empty.
- **Admin Dashboard (`/admin`)**: session-authenticated panel (HMAC-signed `HttpOnly`, `SameSite=Lax` cookie, constant-time credential verification) to view revenue/order stats, create/edit/archive/delete books and bundles, upload/replace PDFs with `%PDF-` magic-byte checks, filter orders, manually resend links, and revoke leaked download tokens.

## Catalog Seed (Idempotent)

| Slug | Title | Price | Track |
| --- | --- | --- | --- |
| `html-for-beginners` | HTML for Beginners | ₦5,000 | Web & JS |
| `css-for-beginners` | CSS for Beginners | ₦5,000 | Web & JS |
| `javascript-for-web-development` | JavaScript for Web Development | ₦7,500 | Web & JS |
| `nodejs-for-beginners` | Node.js for Beginners | ₦7,500 | Web & JS |
| `typescript-for-beginners` | TypeScript for Beginners | ₦7,500 | Web & JS |
| `general-python-for-programming` | General Python for Programming | ₦7,500 | Python |
| `python-for-web-development` | Python for Web Development | ₦7,500 | Python |
| `web-development-fundamentals-5-in-1-edition` | DevManuals 5-in-1 Combined Complete Edition: Web Development Fundamentals | ₦22,500 | Bundle (save ₦10,000; NO Python) |

## Quick Start (Local Development)

1. Copy `.env.example` to `.env` and fill in your Paystack test secret key, plus `ADMIN_USERNAME`, `ADMIN_PASSWORD`, and `SESSION_SECRET` for the `/admin` dashboard:
   ```bash
   cp .env.example .env
   ```
2. Place your raw PDFs inside `private_books/` using the filenames defined in `products.file_path` (e.g. `html-for-beginners.pdf`).
3. Generate Templ code & build CSS (optional if already generated):
   ```bash
   templ generate
   tailwindcss -i static/css/input.css -o static/css/app.css --minify
   ```
4. Run the server (auto-migrates and seeds SQLite on startup):
   ```bash
   go run ./cmd/server
   ```
   To run only migrations and seeding without starting the HTTP server:
   ```bash
   go run ./cmd/server -seed
   ```

## Tests

```bash
go test ./...
```

## Production Build & Linux VPS Deployment (systemd + Caddy)

1. Build the static Linux binary (no CGO needed):
   ```bash
   ./scripts/build.sh
   ```
   (or on Windows PowerShell: `CGO_ENABLED=0`, `GOOS=linux`, `GOARCH=amd64`, `go build -trimpath -ldflags="-s -w" -o bin/devmanuals ./cmd/server`)

2. Create the service user & directories on the VPS:
   ```bash
   sudo useradd --system --home /opt/devmanuals --shell /usr/sbin/nologin devmanuals
   sudo mkdir -p /opt/devmanuals/data /opt/devmanuals/private_books /opt/devmanuals/static
   ```

3. Upload `bin/devmanuals`, `static/`, `private_books/*.pdf`, and a production `.env` (with `ENV=production`, `APP_URL=https://manuals.yourdomain.com`, `DATABASE_PATH=/opt/devmanuals/data/devmanuals.db`, `PRIVATE_BOOKS_DIR=/opt/devmanuals/private_books`, live `PAYSTACK_SECRET_KEY`, and `RESEND_API_KEY`).

4. Fix permissions:
   ```bash
   sudo chown -R devmanuals:devmanuals /opt/devmanuals
   sudo chmod 600 /opt/devmanuals/.env
   sudo chmod 750 /opt/devmanuals/private_books
   ```

5. Install and start the systemd service:
   ```bash
   sudo cp devmanuals.service /etc/systemd/system/devmanuals.service
   sudo systemctl daemon-reload
   sudo systemctl enable --now devmanuals
   sudo systemctl status devmanuals
   ```

6. Configure Caddy using `Caddyfile`:
   ```bash
   sudo cp Caddyfile /etc/caddy/Caddyfile
   sudo systemctl reload caddy
   ```

7. Point your Paystack webhook URL to:
   `https://manuals.yourdomain.com/webhooks/paystack`
