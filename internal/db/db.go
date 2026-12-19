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

// ListActiveProducts returns all active products ordered for the catalog.
func ListActiveProducts(ctx context.Context, sqlDB *sql.DB) ([]models.Product, error) {
	rows, err := sqlDB.QueryContext(ctx, `
		SELECT id, slug, title, subtitle, description, price_kobo, is_bundle,
		       COALESCE(file_path, ''), COALESCE(page_count, 0), is_active, created_at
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
		var p models.Product
		var isBundle, isActive int
		var createdAt string
		if err := rows.Scan(
			&p.ID, &p.Slug, &p.Title, &p.Subtitle, &p.Description,
			&p.PriceKobo, &isBundle, &p.FilePath, &p.PageCount, &isActive, &createdAt,
		); err != nil {
			return nil, err
		}
		p.IsBundle = isBundle == 1
		p.IsActive = isActive == 1
		p.CreatedAt = ParseSQLiteTime(createdAt)
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetProductBySlug returns an active product by slug.
func GetProductBySlug(ctx context.Context, sqlDB *sql.DB, slug string) (*models.Product, error) {
	var p models.Product
	var isBundle, isActive int
	var createdAt string
	err := sqlDB.QueryRowContext(ctx, `
		SELECT id, slug, title, subtitle, description, price_kobo, is_bundle,
		       COALESCE(file_path, ''), COALESCE(page_count, 0), is_active, created_at
		FROM products
		WHERE slug = ? AND is_active = 1
	`, slug).Scan(
		&p.ID, &p.Slug, &p.Title, &p.Subtitle, &p.Description,
		&p.PriceKobo, &isBundle, &p.FilePath, &p.PageCount, &isActive, &createdAt,
	)
	if err != nil {
		return nil, err
	}
	p.IsBundle = isBundle == 1
	p.IsActive = isActive == 1
	p.CreatedAt = ParseSQLiteTime(createdAt)
	return &p, nil
}

// GetProductByID returns a product by ID.
func GetProductByID(ctx context.Context, sqlDB *sql.DB, id string) (*models.Product, error) {
	var p models.Product
	var isBundle, isActive int
	var createdAt string
	err := sqlDB.QueryRowContext(ctx, `
		SELECT id, slug, title, subtitle, description, price_kobo, is_bundle,
		       COALESCE(file_path, ''), COALESCE(page_count, 0), is_active, created_at
		FROM products
		WHERE id = ?
	`, id).Scan(
		&p.ID, &p.Slug, &p.Title, &p.Subtitle, &p.Description,
		&p.PriceKobo, &isBundle, &p.FilePath, &p.PageCount, &isActive, &createdAt,
	)
	if err != nil {
		return nil, err
	}
	p.IsBundle = isBundle == 1
	p.IsActive = isActive == 1
	p.CreatedAt = ParseSQLiteTime(createdAt)
	return &p, nil
}

// ListBundleBooks returns the individual books linked to a bundle via bundle_items.
func ListBundleBooks(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, bundleID string) ([]models.Product, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT p.id, p.slug, p.title, p.subtitle, p.description, p.price_kobo, p.is_bundle,
		       COALESCE(p.file_path, ''), COALESCE(p.page_count, 0), p.is_active, p.created_at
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
		var p models.Product
		var isBundle, isActive int
		var createdAt string
		if err := rows.Scan(
			&p.ID, &p.Slug, &p.Title, &p.Subtitle, &p.Description,
			&p.PriceKobo, &isBundle, &p.FilePath, &p.PageCount, &isActive, &createdAt,
		); err != nil {
			return nil, err
		}
		p.IsBundle = isBundle == 1
		p.IsActive = isActive == 1
		p.CreatedAt = ParseSQLiteTime(createdAt)
		books = append(books, p)
	}
	return books, rows.Err()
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
		SELECT p.title, p.slug, COALESCE(p.page_count, 0),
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
		var expiresAt string
		if err := rows.Scan(
			&l.ProductTitle, &l.ProductSlug, &l.PageCount,
			&l.Token, &l.MaxDownloads, &l.DownloadCount, &expiresAt,
		); err != nil {
			return nil, err
		}
		l.ExpiresAt = ParseSQLiteTime(expiresAt)
		l.URL = fmt.Sprintf("%s/downloads/%s", base, l.Token)
		links = append(links, l)
	}
	return links, rows.Err()
}
