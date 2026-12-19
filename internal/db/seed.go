package db

import (
	"context"
	"database/sql"
	"fmt"
)

type seedProduct struct {
	ID          string
	Slug        string
	Title       string
	Subtitle    string
	Description string
	PriceKobo   int64
	IsBundle    int
	FilePath    sql.NullString
	PageCount   sql.NullInt64
}

const bundleID = "prod-web-js-5-book-bundle"

var seedProducts = []seedProduct{
	{
		ID:          "prod-html-beginners",
		Slug:        "html-beginners",
		Title:       "HTML for Beginners",
		Subtitle:    "Semantic markup, accessibility, forms, and rock-solid document structure.",
		Description: "A concise, hands-on field manual covering modern HTML5 from first principles. Learn how browsers parse markup, structure accessible pages with semantic landmarks, build validated forms, optimize media, and ship clean foundations that stand the test of time.",
		PriceKobo:   500000,
		IsBundle:    0,
		FilePath:    sql.NullString{String: "html-beginners.pdf", Valid: true},
		PageCount:   sql.NullInt64{Valid: false},
	},
	{
		ID:          "prod-css-beginners",
		Slug:        "css-beginners",
		Title:       "CSS for Beginners",
		Subtitle:    "Modern layout systems with Flexbox, Grid, custom properties, and responsive polish.",
		Description: "Stop fighting the cascade. This manual breaks down specificity, the box model, fluid typography, Flexbox, and CSS Grid with clear visual rules and repeatable layout recipes for building sharp, responsive interfaces on every screen size.",
		PriceKobo:   500000,
		IsBundle:    0,
		FilePath:    sql.NullString{String: "css-beginners.pdf", Valid: true},
		PageCount:   sql.NullInt64{Valid: false},
	},
	{
		ID:          "prod-javascript-beginners",
		Slug:        "javascript-beginners",
		Title:       "JavaScript for Beginners",
		Subtitle:    "Core language mastery, DOM interaction, and modern async workflows.",
		Description: "Build genuine fluency in JavaScript without fluff. Covers ES2024+ syntax, closures, array pipelines, DOM events, fetch, Promises, and async/await through pragmatic examples designed for developers who want to understand how the language truly works.",
		PriceKobo:   750000,
		IsBundle:    0,
		FilePath:    sql.NullString{String: "javascript-beginners.pdf", Valid: true},
		PageCount:   sql.NullInt64{Valid: false},
	},
	{
		ID:          "prod-typescript-beginners",
		Slug:        "typescript-beginners",
		Title:       "TypeScript for Beginners",
		Subtitle:    "Practical type safety, generics, narrowing, and strict compiler discipline.",
		Description: "Transition from loose JavaScript to confident, maintainable TypeScript. Learn strict tsconfig defaults, discriminated unions, type narrowing, generics, utility types, and real patterns for typing API payloads, DOM code, and backend services.",
		PriceKobo:   750000,
		IsBundle:    0,
		FilePath:    sql.NullString{String: "typescript-beginners.pdf", Valid: true},
		PageCount:   sql.NullInt64{Valid: false},
	},
	{
		ID:          "prod-nodejs-beginners",
		Slug:        "nodejs-beginners",
		Title:       "Node.js for Beginners",
		Subtitle:    "Server-side JavaScript, HTTP APIs, streams, databases, and production deployment.",
		Description: "Go from browser scripts to dependable backend services. Explore the Node.js event loop, filesystem streams, REST API design, middleware, validation, database access, structured logging, and deployment hygiene for real VPS environments.",
		PriceKobo:   750000,
		IsBundle:    0,
		FilePath:    sql.NullString{String: "nodejs-beginners.pdf", Valid: true},
		PageCount:   sql.NullInt64{Valid: false},
	},
	{
		ID:          "prod-python-general",
		Slug:        "python-general",
		Title:       "General Python for Programming",
		Subtitle:    "Clean Pythonic thinking, automation, data structures, and testing.",
		Description: "Master Python as an everyday engineering tool. Learn core data structures, comprehensions, virtual environments, file/CSV/JSON automation, dataclasses, exception handling, and pytest so you can write readable scripts and reliable software.",
		PriceKobo:   750000,
		IsBundle:    0,
		FilePath:    sql.NullString{String: "python-general.pdf", Valid: true},
		PageCount:   sql.NullInt64{Valid: false},
	},
	{
		ID:          "prod-python-web-dev",
		Slug:        "python-web-dev",
		Title:       "Python for Web Development",
		Subtitle:    "HTTP servers, APIs, templates, databases, and secure production deployments.",
		Description: "Take your Python skills straight to the web. Covers WSGI/ASGI architecture, routing, form handling, server-rendered templates, SQL persistence, session security, background jobs, and practical deployment patterns for Linux servers.",
		PriceKobo:   750000,
		IsBundle:    0,
		FilePath:    sql.NullString{String: "python-web-dev.pdf", Valid: true},
		PageCount:   sql.NullInt64{Valid: false},
	},
	{
		ID:          bundleID,
		Slug:        "web-js-5-book-bundle",
		Title:       "Complete 5-Book Web & JavaScript Bundle",
		Subtitle:    "HTML, CSS, JavaScript, TypeScript & Node.js: save ₦10,000 today.",
		Description: "The complete modern web engineering track in one curated digital edition. Includes all five Web & JavaScript manuals: HTML, CSS, JavaScript, TypeScript, and Node.js in one combined PDF download. (Python manuals are sold separately.)",
		PriceKobo:   2250000,
		IsBundle:    1,
		FilePath:    sql.NullString{String: "web-js-5-book-bundle.pdf", Valid: true},
		PageCount:   sql.NullInt64{Valid: false},
	},
}

// Only the 5 Web & JavaScript books belong to the bundle (NO Python books).
var webJSBundleBookIDs = []string{
	"prod-html-beginners",
	"prod-css-beginners",
	"prod-javascript-beginners",
	"prod-typescript-beginners",
	"prod-nodejs-beginners",
}

// Seed idempotently inserts or updates the DevManuals catalog and bundle mappings.
func Seed(ctx context.Context, sqlDB *sql.DB) error {
	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin seed tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO products (id, slug, title, subtitle, description, price_kobo, is_bundle, file_path, page_count, is_active)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1)
		ON CONFLICT(id) DO UPDATE SET
			slug = excluded.slug,
			title = excluded.title,
			subtitle = excluded.subtitle,
			description = excluded.description,
			price_kobo = excluded.price_kobo,
			is_bundle = excluded.is_bundle,
			file_path = excluded.file_path,
			page_count = excluded.page_count,
			is_active = excluded.is_active
	`)
	if err != nil {
		return fmt.Errorf("prepare product upsert: %w", err)
	}
	defer stmt.Close()

	for _, p := range seedProducts {
		if _, err := stmt.ExecContext(ctx,
			p.ID, p.Slug, p.Title, p.Subtitle, p.Description,
			p.PriceKobo, p.IsBundle, p.FilePath, p.PageCount,
		); err != nil {
			return fmt.Errorf("upsert product %s: %w", p.Slug, err)
		}
	}

	// Keep bundle membership strictly aligned to the 5 Web & JS books.
	if _, err := tx.ExecContext(ctx, `DELETE FROM bundle_items WHERE bundle_id = ?`, bundleID); err != nil {
		return fmt.Errorf("clear bundle_items: %w", err)
	}

	linkStmt, err := tx.PrepareContext(ctx, `
		INSERT OR IGNORE INTO bundle_items (bundle_id, book_id) VALUES (?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare bundle link insert: %w", err)
	}
	defer linkStmt.Close()

	for _, bookID := range webJSBundleBookIDs {
		if _, err := linkStmt.ExecContext(ctx, bundleID, bookID); err != nil {
			return fmt.Errorf("link bundle item %s: %w", bookID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit seed tx: %w", err)
	}
	return nil
}
