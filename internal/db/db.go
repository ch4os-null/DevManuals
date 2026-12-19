package db

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"devmanuals/internal/models"
)

//go:embed schema.sql
var schemaSQL string

// Open opens a pure-Go SQLite database via modernc.org/sqlite, configures WAL mode,
// foreign keys, and busy_timeout, and ensures parent directories exist.
func Open(dbPath string) (*sql.DB, error) {
	isMemory := dbPath == ":memory:" || strings.HasPrefix(dbPath, "file::memory:")
	if !isMemory {
		dir := filepath.Dir(dbPath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create database directory: %w", err)
			}
		}
	}

	dsn := dbPath
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	if !strings.Contains(dsn, "_pragma=") {
		dsn = fmt.Sprintf("%s%s_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)", dsn, sep)
	}

	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	// Single connection keeps SQLite writes serialized cleanly without in-process
	// SQLITE_BUSY contention on both Windows and Linux (and preserves :memory: DBs).
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxLifetime(0)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA busy_timeout=5000;",
	}
	for _, p := range pragmas {
		if _, err := sqlDB.Exec(p); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("apply pragma %q: %w", p, err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	return sqlDB, nil
}

// Migrate applies the embedded schema.sql idempotently.
func Migrate(sqlDB *sql.DB) error {
	if _, err := sqlDB.Exec(schemaSQL); err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	return nil
}

// ParseSQLiteTime parses timestamps stored either as RFC3339 or SQLite's CURRENT_TIMESTAMP format.
func ParseSQLiteTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func scanProductRow(rows interface{ Scan(...any) error }) (models.Product, error) {
	var p models.Product
	var isBundle, isActive int
	var pageCount sql.NullInt64
	var createdAt string
	err := rows.Scan(
		&p.ID, &p.Slug, &p.Title, &p.Subtitle, &p.Description,
		&p.PriceKobo, &isBundle, &p.FilePath, &pageCount, &isActive, &createdAt,
	)
	if err != nil {
		return p, err
	}
	p.IsBundle = isBundle == 1
	p.IsActive = isActive == 1
	if pageCount.Valid && pageCount.Int64 > 0 {
		v := int(pageCount.Int64)
		p.PageCount = &v
	}
	p.CreatedAt = ParseSQLiteTime(createdAt)
	return p, nil
}

// ListActiveProducts returns all active products ordered for the catalog.
func ListActiveProducts(ctx context.Context, sqlDB *sql.DB) ([]models.Product, error) {
	rows, err := sqlDB.QueryContext(ctx, `
		SELECT id, slug, title, subtitle, description, price_kobo, is_bundle,
		       COALESCE(file_path, ''), page_count, is_active, created_at
		FROM products
		WHERE is_active = 1
		ORDER BY is_bundle DESC, rowid ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []models.Product
	for rows.Next() {
		p, err := scanProductRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListAllProducts returns all products (including inactive/archived ones) for /admin/books.
func ListAllProducts(ctx context.Context, sqlDB *sql.DB) ([]models.Product, error) {
	rows, err := sqlDB.QueryContext(ctx, `
		SELECT id, slug, title, subtitle, description, price_kobo, is_bundle,
		       COALESCE(file_path, ''), page_count, is_active, created_at
		FROM products
		ORDER BY is_active DESC, is_bundle DESC, rowid ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []models.Product
	for rows.Next() {
		p, err := scanProductRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetProductBySlug returns an active product by slug.
func GetProductBySlug(ctx context.Context, sqlDB *sql.DB, slug string) (*models.Product, error) {
	row := sqlDB.QueryRowContext(ctx, `
		SELECT id, slug, title, subtitle, description, price_kobo, is_bundle,
		       COALESCE(file_path, ''), page_count, is_active, created_at
		FROM products
		WHERE slug = ? AND is_active = 1
	`, slug)
	p, err := scanProductRow(row)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// GetProductByID returns a product by ID (active or inactive).
func GetProductByID(ctx context.Context, sqlDB *sql.DB, id string) (*models.Product, error) {
	row := sqlDB.QueryRowContext(ctx, `
		SELECT id, slug, title, subtitle, description, price_kobo, is_bundle,
		       COALESCE(file_path, ''), page_count, is_active, created_at
		FROM products
		WHERE id = ?
	`, id)
	p, err := scanProductRow(row)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// ListBundleBooks returns the individual books linked to a bundle via bundle_items.
func ListBundleBooks(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, bundleID string) ([]models.Product, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT p.id, p.slug, p.title, p.subtitle, p.description, p.price_kobo, p.is_bundle,
		       COALESCE(p.file_path, ''), p.page_count, p.is_active, p.created_at
		FROM bundle_items bi
		JOIN products p ON p.id = bi.book_id
		WHERE bi.bundle_id = ?
		ORDER BY p.rowid ASC
	`, bundleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var books []models.Product
	for rows.Next() {
		p, err := scanProductRow(rows)
		if err != nil {
			return nil, err
		}
		books = append(books, p)
	}
	return books, rows.Err()
}

// ListBundleBookIDs returns the set of book IDs currently linked to a bundle.
func ListBundleBookIDs(ctx context.Context, sqlDB *sql.DB, bundleID string) (map[string]bool, error) {
	rows, err := sqlDB.QueryContext(ctx, `SELECT book_id FROM bundle_items WHERE bundle_id = ?`, bundleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// GetOrderByReference retrieves an order by its Paystack reference.
func GetOrderByReference(ctx context.Context, sqlDB *sql.DB, ref string) (*models.Order, error) {
	var o models.Order
	var paidAt sql.NullString
	var createdAt string
	err := sqlDB.QueryRowContext(ctx, `
		SELECT id, paystack_reference, product_id, buyer_name, buyer_email,
		       amount_kobo, status, paid_at, created_at
		FROM orders
		WHERE paystack_reference = ?
	`, ref).Scan(
		&o.ID, &o.PaystackReference, &o.ProductID, &o.BuyerName, &o.BuyerEmail,
		&o.AmountKobo, &o.Status, &paidAt, &createdAt,
	)
	if err != nil {
		return nil, err
	}
	if paidAt.Valid && paidAt.String != "" {
		t := ParseSQLiteTime(paidAt.String)
		if !t.IsZero() {
			o.PaidAt = &t
		}
	}
	o.CreatedAt = ParseSQLiteTime(createdAt)
	return &o, nil
}

// ListLatestDownloadLinksForOrder returns the most recent token per product for a paid order.
func ListLatestDownloadLinksForOrder(ctx context.Context, sqlDB *sql.DB, orderID, appURL string) ([]models.DownloadLink, error) {
	rows, err := sqlDB.QueryContext(ctx, `
		SELECT dt.id, p.title, p.slug, p.page_count,
		       dt.token, dt.max_downloads, dt.download_count, dt.expires_at
		FROM download_tokens dt
		JOIN products p ON p.id = dt.product_id
		WHERE dt.order_id = ?
		  AND dt.rowid IN (
			SELECT MAX(dt2.rowid)
			FROM download_tokens dt2
			WHERE dt2.order_id = ?
			GROUP BY dt2.product_id
		  )
		ORDER BY p.rowid ASC
	`, orderID, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	base := strings.TrimRight(appURL, "/")
	var links []models.DownloadLink
	for rows.Next() {
		var l models.DownloadLink
		var pageCount sql.NullInt64
		var expiresAt string
		if err := rows.Scan(
			&l.ID, &l.ProductTitle, &l.ProductSlug, &pageCount,
			&l.Token, &l.MaxDownloads, &l.DownloadCount, &expiresAt,
		); err != nil {
			return nil, err
		}
		if pageCount.Valid && pageCount.Int64 > 0 {
			v := int(pageCount.Int64)
			l.PageCount = &v
		}
		l.ExpiresAt = ParseSQLiteTime(expiresAt)
		l.URL = fmt.Sprintf("%s/downloads/%s", base, l.Token)
		links = append(links, l)
	}
	return links, rows.Err()
}

// ListAllTokensForOrder returns all download tokens issued for an order (newest first).
func ListAllTokensForOrder(ctx context.Context, sqlDB *sql.DB, orderID, appURL string) ([]models.DownloadLink, error) {
	rows, err := sqlDB.QueryContext(ctx, `
		SELECT dt.id, p.title, p.slug, p.page_count,
		       dt.token, dt.max_downloads, dt.download_count, dt.expires_at
		FROM download_tokens dt
		JOIN products p ON p.id = dt.product_id
		WHERE dt.order_id = ?
		ORDER BY dt.rowid DESC
	`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	base := strings.TrimRight(appURL, "/")
	var links []models.DownloadLink
	for rows.Next() {
		var l models.DownloadLink
		var pageCount sql.NullInt64
		var expiresAt string
		if err := rows.Scan(
			&l.ID, &l.ProductTitle, &l.ProductSlug, &pageCount,
			&l.Token, &l.MaxDownloads, &l.DownloadCount, &expiresAt,
		); err != nil {
			return nil, err
		}
		if pageCount.Valid && pageCount.Int64 > 0 {
			v := int(pageCount.Int64)
			l.PageCount = &v
		}
		l.ExpiresAt = ParseSQLiteTime(expiresAt)
		l.URL = fmt.Sprintf("%s/downloads/%s", base, l.Token)
		links = append(links, l)
	}
	return links, rows.Err()
}

// GetAdminDashboardStats computes overview metrics for GET /admin.
func GetAdminDashboardStats(ctx context.Context, sqlDB *sql.DB) (models.AdminDashboardStats, error) {
	var stats models.AdminDashboardStats
	err := sqlDB.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(amount_kobo), 0), COUNT(*)
		FROM orders WHERE status = 'paid'
	`).Scan(&stats.TotalRevenueKobo, &stats.PaidOrders)
	if err != nil {
		return stats, err
	}
	if err := sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders WHERE status = 'pending'`).Scan(&stats.PendingOrders); err != nil {
		return stats, err
	}
	if err := sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM products WHERE is_active = 1`).Scan(&stats.ActiveBooks); err != nil {
		return stats, err
	}
	return stats, nil
}

// ListOrders returns orders optionally filtered by status ("all", "paid", "pending", "failed").
func ListOrders(ctx context.Context, sqlDB *sql.DB, status string, limit int) ([]models.AdminOrderRow, error) {
	query := `
		SELECT o.id, o.paystack_reference, o.product_id, o.buyer_name, o.buyer_email,
		       o.amount_kobo, o.status, o.paid_at, o.created_at,
		       p.title, p.slug
		FROM orders o
		JOIN products p ON p.id = o.product_id
	`
	var args []any
	if status == "paid" || status == "pending" || status == "failed" {
		query += ` WHERE o.status = ?`
		args = append(args, status)
	}
	query += ` ORDER BY o.rowid DESC`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}

	rows, err := sqlDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []models.AdminOrderRow
	for rows.Next() {
		var r models.AdminOrderRow
		var paidAt sql.NullString
		var createdAt string
		if err := rows.Scan(
			&r.Order.ID, &r.Order.PaystackReference, &r.Order.ProductID,
			&r.Order.BuyerName, &r.Order.BuyerEmail, &r.Order.AmountKobo,
			&r.Order.Status, &paidAt, &createdAt,
			&r.ProductTitle, &r.ProductSlug,
		); err != nil {
			return nil, err
		}
		if paidAt.Valid && paidAt.String != "" {
			t := ParseSQLiteTime(paidAt.String)
			if !t.IsZero() {
				r.Order.PaidAt = &t
			}
		}
		r.Order.CreatedAt = ParseSQLiteTime(createdAt)
		out = append(out, r)
	}
	return out, rows.Err()
}

// CountOrdersForProduct returns how many orders reference a product ID.
func CountOrdersForProduct(ctx context.Context, sqlDB *sql.DB, productID string) (int, error) {
	var count int
	err := sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders WHERE product_id = ?`, productID).Scan(&count)
	return count, err
}

// CountBundleItems returns how many books are linked to a bundle ID.
func CountBundleItems(ctx context.Context, sqlDB *sql.DB, bundleID string) (int, error) {
	var count int
	err := sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM bundle_items WHERE bundle_id = ?`, bundleID).Scan(&count)
	return count, err
}
