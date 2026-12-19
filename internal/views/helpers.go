package views

import (
	"fmt"
	"time"

	"devmanuals/internal/models"
)

// HomePageData holds all view data for the storefront homepage.
type HomePageData struct {
	Bundle      *models.Product
	BundleBooks []models.Product
	BundleValue int64 // Sum of individual book prices in kobo
	SavingsKobo int64 // BundleValue - Bundle.PriceKobo
	WebJSBooks  []models.Product
	PythonBooks []models.Product
}

// BookPageData holds view data for GET /books/{slug}.
type BookPageData struct {
	Product     models.Product
	Meta        models.BookMeta
	BundleBooks []models.Product // Populated when viewing the bundle page
	BundleRef   *models.Product  // Upsell reference to the 5-book bundle for Web & JS books
	SavingsKobo int64
}

// SuccessPageData holds view data for GET /order/success and GET /order/status.
type SuccessPageData struct {
	Reference    string
	Order        *models.Order
	ProductTitle string
	Links        []models.DownloadLink
	NotFound     bool
}

// ResendPageData holds view data for GET/POST /resend-link.
type ResendPageData struct {
	Submitted bool
	Message   string
	ErrorMsg  string
}

func coverImagePath(slug string) string {
	return fmt.Sprintf("/static/images/cover-%s.svg", slug)
}

func formatExpiry(t time.Time) string {
	if t.IsZero() {
		return "Soon"
	}
	return t.UTC().Format("02 Jan 2006 · 15:04 UTC")
}

// accentBadgeClasses returns complete literal Tailwind classes for Tailwind's static scanner.
func accentBadgeClasses(slug string) string {
	switch slug {
	case "html-beginners":
		return "bg-orange-500/10 text-orange-300 border-orange-500/25"
	case "css-beginners":
		return "bg-sky-500/10 text-sky-300 border-sky-500/25"
	case "javascript-beginners":
		return "bg-yellow-500/10 text-yellow-300 border-yellow-500/25"
	case "typescript-beginners":
		return "bg-blue-500/10 text-blue-300 border-blue-500/25"
	case "nodejs-beginners":
		return "bg-emerald-500/10 text-emerald-300 border-emerald-500/25"
	case "python-general":
		return "bg-amber-500/10 text-amber-300 border-amber-500/25"
	case "python-web-dev":
		return "bg-teal-500/10 text-teal-300 border-teal-500/25"
	default:
		return "bg-emerald-500/10 text-emerald-300 border-emerald-500/25"
	}
}

func isWebJSBook(slug string) bool {
	switch slug {
	case "html-beginners", "css-beginners", "javascript-beginners", "typescript-beginners", "nodejs-beginners":
		return true
	default:
		return false
	}
}

// CheckoutErrorPayload carries an inline validation/API error for HTMX checkout form swaps.
type CheckoutErrorPayload struct {
	Message string
}
