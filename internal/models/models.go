package models

import (
	"fmt"
	"strings"
	"time"
)

// Product represents a book or bundle stored in the products table.
type Product struct {
	ID          string
	Slug        string
	Title       string
	Subtitle    string
	Description string
	PriceKobo   int64
	IsBundle    bool
	FilePath    string // Filename inside PRIVATE_BOOKS_DIR (also used by single-file bundles)
	PageCount   *int   // Nullable; omitted in UI when nil or <= 0
	IsActive    bool
	CreatedAt   time.Time
}

// PriceNaira formats the product price in Nigerian Naira (e.g. "₦5,000").
func (p Product) PriceNaira() string {
	return FormatNaira(p.PriceKobo)
}

// PriceNairaValue returns the whole/decimal Naira value for form inputs.
func (p Product) PriceNairaValue() string {
	naira := p.PriceKobo / 100
	rem := p.PriceKobo % 100
	if rem == 0 {
		return fmt.Sprintf("%d", naira)
	}
	return fmt.Sprintf("%d.%02d", naira, rem)
}

// HasPageCount reports whether a positive page count is set.
func (p Product) HasPageCount() bool {
	return p.PageCount != nil && *p.PageCount > 0
}

// FormatNaira converts an integer amount in kobo to a formatted Naira string.
// Whole Naira values omit ".00" for crisp editorial display.
func FormatNaira(kobo int64) string {
	negative := kobo < 0
	if negative {
		kobo = -kobo
	}
	naira := kobo / 100
	rem := kobo % 100

	s := formatWithCommas(naira)
	var out string
	if rem == 0 {
		out = fmt.Sprintf("₦%s", s)
	} else {
		out = fmt.Sprintf("₦%s.%02d", s, rem)
	}
	if negative {
		return "-" + out
	}
	return out
}

func formatWithCommas(n int64) string {
	raw := fmt.Sprintf("%d", n)
	if len(raw) <= 3 {
		return raw
	}
	var b strings.Builder
	rem := len(raw) % 3
	if rem > 0 {
		b.WriteString(raw[:rem])
		b.WriteByte(',')
	}
	for i := rem; i < len(raw); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(raw[i : i+3])
	}
	return b.String()
}

// Order status constants matching the database CHECK constraint.
const (
	OrderStatusPending = "pending"
	OrderStatusPaid    = "paid"
	OrderStatusFailed  = "failed"
)

// Order represents a row in the orders table.
type Order struct {
	ID                string
	PaystackReference string
	ProductID         string
	BuyerName         string
	BuyerEmail        string
	AmountKobo        int64
	Status            string
	PaidAt            *time.Time
	CreatedAt         time.Time
}

// AmountNaira formats the order amount in Naira.
func (o Order) AmountNaira() string {
	return FormatNaira(o.AmountKobo)
}

// DownloadToken represents a row in the download_tokens table.
type DownloadToken struct {
	ID            string
	OrderID       string
	ProductID     string
	Token         string
	MaxDownloads  int
	DownloadCount int
	ExpiresAt     time.Time
	CreatedAt     time.Time
}

// DownloadLink combines a download token with its product metadata for UI and email rendering.
type DownloadLink struct {
	ID            string
	ProductTitle  string
	ProductSlug   string
	PageCount     *int
	Token         string
	URL           string
	MaxDownloads  int
	DownloadCount int
	ExpiresAt     time.Time
}

// HasPageCount reports whether a positive page count is set.
func (d DownloadLink) HasPageCount() bool {
	return d.PageCount != nil && *d.PageCount > 0
}

// RemainingDownloads returns how many downloads remain on this token.
func (d DownloadLink) RemainingDownloads() int {
	rem := d.MaxDownloads - d.DownloadCount
	if rem < 0 {
		return 0
	}
	return rem
}

// IsExpired reports whether the token is past its expiry time.
func (d DownloadLink) IsExpired() bool {
	return !time.Now().UTC().Before(d.ExpiresAt.UTC())
}

// AdminDashboardStats holds summary metrics for GET /admin.
type AdminDashboardStats struct {
	TotalRevenueKobo int64
	PaidOrders       int
	PendingOrders    int
	ActiveBooks      int
}

// AdminOrderRow combines an order with its product title and tokens for admin views.
type AdminOrderRow struct {
	Order        Order
	ProductTitle string
	ProductSlug  string
	Tokens       []DownloadLink
}

// AdminProductRow combines a product with PDF presence and order count for /admin/books.
type AdminProductRow struct {
	Product    Product
	PDFExists  bool
	OrderCount int
	BundleSize int
}

// BookMeta holds non-schema editorial presentation data for each catalog slug.
type BookMeta struct {
	Track       string // "web-js", "python", or "bundle"
	TrackLabel  string
	Edition     string
	Badge       string
	AccentColor string
	CoverCode   string
	Level       string
	Highlights  []string
	Chapters    []string
}

var catalogMeta = map[string]BookMeta{
	"html-for-beginners": {
		Track:       "web-js",
		TrackLabel:  "Web & JS Track",
		Edition:     "Vol. 01",
		Badge:       "Foundation",
		AccentColor: "#F97316",
		CoverCode:   "HTML",
		Level:       "Beginner",
		Highlights: []string{
			"Semantic document structure using modern HTML5 landmarks and elements",
			"Accessible forms with native validation, labels, and keyboard navigation",
			"Tables, media embeds, responsive images, and lazy-loading patterns",
			"Document metadata, Open Graph tags, and practical SEO fundamentals",
			"Building clean, screen-reader-friendly markup ready for CSS and JS",
		},
		Chapters: []string{
			"01. How the Web and Browsers Parse HTML",
			"02. Document Structure and Semantic Landmarks",
			"03. Headings, Text Hierarchy, Links, and Lists",
			"04. Images, Responsive Media, and Figures",
			"05. Data Tables and Accessible Captions",
			"06. Forms, Input Types, and Native Validation",
			"07. Accessibility Essentials, ARIA Basics, and SEO Metadata",
		},
	},
	"css-for-beginners": {
		Track:       "web-js",
		TrackLabel:  "Web & JS Track",
		Edition:     "Vol. 02",
		Badge:       "Foundation",
		AccentColor: "#38BDF8",
		CoverCode:   "CSS",
		Level:       "Beginner",
		Highlights: []string{
			"Mastering the box model, cascade, specificity, and CSS custom properties",
			"Modern layouts with Flexbox and CSS Grid without fragile hacks",
			"Responsive typography, fluid spacing, and mobile-first media queries",
			"Subtle transitions, focus states, and dark-mode friendly color systems",
			"Architecting maintainable stylesheets for real multi-page sites",
		},
		Chapters: []string{
			"01. Selectors, the Cascade, and Specificity Rules",
			"02. The Box Model, Margin Collapse, and Sizing",
			"03. Typography, Color Systems, and CSS Variables",
			"04. Flexbox for Navigation and Component Layouts",
			"05. CSS Grid for Multi-Column Editorial Pages",
			"06. Responsive Design and Mobile-First Media Queries",
			"07. Transitions, Focus States, and Stylesheet Organization",
		},
	},
	"javascript-for-web-development": {
		Track:       "web-js",
		TrackLabel:  "Web & JS Track",
		Edition:     "Vol. 03",
		Badge:       "Core Language",
		AccentColor: "#FACC15",
		CoverCode:   "JS",
		Level:       "Beginner",
		Highlights: []string{
			"Variables, scope, closures, functions, and clean ES2024+ syntax",
			"Working confidently with arrays, objects, destructuring, and modules",
			"DOM manipulation, event delegation, and interactive UI patterns",
			"Asynchronous JavaScript: Promises, async/await, and fetch error handling",
			"Debugging techniques and state organization for browser apps",
		},
		Chapters: []string{
			"01. Values, Types, Operators, and Control Flow",
			"02. Functions, Lexical Scope, and Closures",
			"03. Arrays, Objects, Destructuring, and Modern Syntax",
			"04. DOM Selection, Events, and UI Delegation",
			"05. Asynchronous JavaScript: Promises and async/await",
			"06. Working with Fetch, JSON, and API Errors",
			"07. ES Modules, Debugging, and Practical Browser State",
		},
	},
	"typescript-for-beginners": {
		Track:       "web-js",
		TrackLabel:  "Web & JS Track",
		Edition:     "Vol. 04",
		Badge:       "Type Safety",
		AccentColor: "#60A5FA",
		CoverCode:   "TS",
		Level:       "Beginner-Intermediate",
		Highlights: []string{
			"Gradual typing mental models, strict mode, and compiler configuration",
			"Interfaces, type aliases, union types, and discriminated unions",
			"Generics, utility types (Pick, Omit, Partial, Record), and inference",
			"Type narrowing, custom type guards, and eliminating unsafe any",
			"Typing API responses, DOM events, and real-world Node.js modules",
		},
		Chapters: []string{
			"01. Why Static Types Matter and Strict tsconfig Setup",
			"02. Primitives, Arrays, Objects, and Type Inference",
			"03. Union Types, Literal Types, and Narrowing",
			"04. Interfaces, Type Aliases, and Clear Contracts",
			"05. Generics and Built-In Utility Types",
			"06. Typing Forms, DOM Events, and API Responses",
			"07. Structuring Safe TypeScript Builds and Refactoring",
		},
	},
	"nodejs-for-beginners": {
		Track:       "web-js",
		TrackLabel:  "Web & JS Track",
		Edition:     "Vol. 05",
		Badge:       "Backend",
		AccentColor: "#34D399",
		CoverCode:   "NODE",
		Level:       "Beginner-Intermediate",
		Highlights: []string{
			"Understanding the Node.js runtime, event loop, streams, and file I/O",
			"Designing RESTful HTTP servers, routing, middleware, and validation",
			"Environment variables, configuration hygiene, and structured logging",
			"Working with SQLite/Postgres data layers and secure error handling",
			"Testing, graceful shutdown, and deploying native Node services",
		},
		Chapters: []string{
			"01. The Node.js Runtime, Event Loop, and Module System",
			"02. File Paths, Buffers, Streams, and Async File I/O",
			"03. Building HTTP Servers and Clean REST Endpoints",
			"04. Middleware, Input Validation, and Auth Basics",
			"05. Database Persistence with Parameterized Queries",
			"06. Environment Config, Logging, and Error Handling",
			"07. Testing, Graceful Shutdown, and Linux VPS Deployment",
		},
	},
	"general-python-for-programming": {
		Track:       "python",
		TrackLabel:  "Python Track",
		Edition:     "Vol. 01",
		Badge:       "Core Python",
		AccentColor: "#F59E0B",
		CoverCode:   "PY",
		Level:       "Beginner",
		Highlights: []string{
			"Clean, Pythonic syntax: collections, comprehensions, and control flow",
			"Writing reusable functions, modules, packages, and virtual environments",
			"File handling, JSON/CSV automation, and structured exception handling",
			"Object-oriented programming and dataclasses without over-engineering",
			"Testing fundamentals with pytest and practical CLI scripting",
		},
		Chapters: []string{
			"01. Python Setup, Virtual Environments, and Core Syntax",
			"02. Lists, Dictionaries, Sets, and Comprehensions",
			"03. Functions, Arguments, Modules, and Packages",
			"04. Files, JSON, CSV, and Everyday Automation Scripts",
			"05. Exception Handling and Defensive Input Checks",
			"06. Classes, Dataclasses, and Clean Code Organization",
			"07. Logging, CLI Tools, and Automated Testing with pytest",
		},
	},
	"python-for-web-development": {
		Track:       "python",
		TrackLabel:  "Python Track",
		Edition:     "Vol. 02",
		Badge:       "Web Backend",
		AccentColor: "#2DD4BF",
		CoverCode:   "PYWEB",
		Level:       "Beginner-Intermediate",
		Highlights: []string{
			"HTTP fundamentals, request/response lifecycles, and routing in Python",
			"Building fast, type-hinted APIs and server-rendered pages",
			"Templates, form validation, CSRF protection, and session security",
			"Database modeling, migrations, and parameterized SQL queries",
			"Packaging, Gunicorn/Uvicorn deployment, and production checklists",
		},
		Chapters: []string{
			"01. HTTP Fundamentals, WSGI/ASGI, and Project Layout",
			"02. Routing, Request Parsing, and Input Validation",
			"03. Server-Rendered Templates and Safe Form Handling",
			"04. Sessions, Authentication, and CSRF Protection",
			"05. Databases, Models, and Schema Migrations",
			"06. Designing JSON APIs and Background Tasks",
			"07. Production Deployment, Reverse Proxies, and Monitoring",
		},
	},
	"web-development-fundamentals-5-in-1-edition": {
		Track:       "bundle",
		TrackLabel:  "Complete Track",
		Edition:     "5-in-1 Set",
		Badge:       "Best Value · Save ₦10,000",
		AccentColor: "#10B981",
		CoverCode:   "5x",
		Level:       "Beginner to Backend",
		Highlights: []string{
			"All 5 Web Development manuals combined in one crisp, DRM-free PDF",
			"HTML, CSS, JavaScript, TypeScript, and Node.js in one cohesive path",
			"Save ₦10,000 compared to buying each manual separately (₦32,500 value)",
			"Instant download link issued immediately after payment",
			"Self-service link recovery whenever you need a fresh download token",
		},
		Chapters: []string{
			"Track 01: HTML for Beginners - Semantic markup, forms, media, and accessibility",
			"Track 02: CSS for Beginners - Flexbox, Grid, custom properties, and responsive layouts",
			"Track 03: JavaScript for Web Development - Core syntax, DOM events, Promises, and async APIs",
			"Track 04: TypeScript for Beginners - Strict typing, narrowing, generics, and safe builds",
			"Track 05: Node.js for Beginners - HTTP servers, streams, SQL persistence, and deployment",
		},
	},
}

// GetBookMeta returns editorial metadata for a product slug.
func GetBookMeta(slug string) BookMeta {
	if m, ok := catalogMeta[slug]; ok {
		return m
	}
	return BookMeta{
		Track:       "web-js",
		TrackLabel:  "Manual",
		Edition:     "Ed. 01",
		Badge:       "PDF Manual",
		AccentColor: "#94A3B8",
		CoverCode:   "DM",
		Level:       "All Levels",
	}
}
