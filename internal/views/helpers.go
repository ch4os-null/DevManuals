package views

import (
	"fmt"
	"time"

	"devmanuals/internal/models"
)

// CategoryOption represents a catalog filter pill.
type CategoryOption struct {
	Key   string
	Label string
}

// CatalogCategories returns the ordered category filter pills.
func CatalogCategories() []CategoryOption {
	return []CategoryOption{
		{Key: "all", Label: "All books"},
		{Key: "bundle", Label: "Bundle"},
		{Key: "html-css", Label: "HTML & CSS"},
		{Key: "javascript", Label: "JavaScript"},
		{Key: "typescript", Label: "TypeScript"},
		{Key: "nodejs", Label: "Node.js"},
		{Key: "python", Label: "Python"},
	}
}

// HomePageData holds all view data for the storefront homepage.
type HomePageData struct {
	Bundle       *models.Product
	BundleBooks  []models.Product
	BundleValue  int64 // Sum of individual book prices in kobo
	SavingsKobo  int64 // BundleValue - Bundle.PriceKobo
	CatalogItems []models.Product
	Category     string
	Sort         string
}

// BookPageData holds view data for GET /books/{slug}.
type BookPageData struct {
	Product     models.Product
	Meta        models.BookMeta
	BundleBooks []models.Product // Populated when viewing the bundle page
	BundleRef   *models.Product  // Upsell reference to the 5-in-1 bundle for Web & JS books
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

// cardStageBg returns a unique pastel background class per catalog item.
// Complete literal Tailwind class names are used so Tailwind's static scanner keeps them.
func cardStageBg(slug string) string {
	switch slug {
	case "web-development-fundamentals-5-in-1-edition":
		return "bg-[#DCEEE7]" // sage
	case "html-for-beginners":
		return "bg-[#FBF1DC]" // warm amber
	case "css-for-beginners":
		return "bg-[#E4EFFB]" // soft blue
	case "javascript-for-web-development":
		return "bg-[#FDECE2]" // peach
	case "typescript-for-beginners":
		return "bg-[#ECE8FC]" // lavender
	case "nodejs-for-beginners":
		return "bg-[#E0F5EE]" // mint
	case "general-python-for-programming":
		return "bg-[#FBE9EE]" // soft rose
	case "python-for-web-development":
		return "bg-[#E1F3F8]" // cyan
	default:
		return "bg-slate-100"
	}
}

// cardEditionCode returns the bottom-right monospace edition code (01 / DM .. 08 / DM).
func cardEditionCode(slug string) string {
	switch slug {
	case "web-development-fundamentals-5-in-1-edition":
		return "01 / DM"
	case "html-for-beginners":
		return "02 / DM"
	case "css-for-beginners":
		return "03 / DM"
	case "javascript-for-web-development":
		return "04 / DM"
	case "typescript-for-beginners":
		return "05 / DM"
	case "nodejs-for-beginners":
		return "06 / DM"
	case "general-python-for-programming":
		return "07 / DM"
	case "python-for-web-development":
		return "08 / DM"
	default:
		return "DM"
	}
}

// cardMetaLabel returns the monospace uppercase meta line shown above each card title.
func cardMetaLabel(slug string) string {
	switch slug {
	case "web-development-fundamentals-5-in-1-edition":
		return "5-IN-1 EDITION / PDF"
	case "html-for-beginners":
		return "HTML / PDF"
	case "css-for-beginners":
		return "CSS / PDF"
	case "javascript-for-web-development":
		return "JAVASCRIPT / PDF"
	case "typescript-for-beginners":
		return "TYPESCRIPT / PDF"
	case "nodejs-for-beginners":
		return "NODE.JS / PDF"
	case "general-python-for-programming":
		return "PYTHON / PDF"
	case "python-for-web-development":
		return "PYTHON WEB / PDF"
	default:
		return "MANUAL / PDF"
	}
}

// cardCoverTilt applies subtle alternating editorial book tilts on the pastel card stage.
func cardCoverTilt(slug string) string {
	switch slug {
	case "web-development-fundamentals-5-in-1-edition", "javascript-for-web-development", "general-python-for-programming":
		return "-rotate-2 group-hover:rotate-0"
	case "html-for-beginners", "typescript-for-beginners", "python-for-web-development":
		return "rotate-2 group-hover:rotate-0"
	case "css-for-beginners", "nodejs-for-beginners":
		return "-rotate-1 group-hover:rotate-0"
	default:
		return "rotate-0"
	}
}

// accentBadgeClasses returns light-theme badge classes for secondary pages (/books/{slug}).
func accentBadgeClasses(slug string) string {
	switch slug {
	case "html-for-beginners":
		return "bg-orange-50 text-orange-700 border-orange-200"
	case "css-for-beginners":
		return "bg-blue-50 text-blue-700 border-blue-200"
	case "javascript-for-web-development":
		return "bg-amber-50 text-amber-800 border-amber-200"
	case "typescript-for-beginners":
		return "bg-violet-50 text-violet-700 border-violet-200"
	case "nodejs-for-beginners":
		return "bg-emerald-50 text-emerald-800 border-emerald-200"
	case "general-python-for-programming":
		return "bg-rose-50 text-rose-700 border-rose-200"
	case "python-for-web-development":
		return "bg-cyan-50 text-cyan-800 border-cyan-200"
	default:
		return "bg-[#7EE7C6]/25 text-[#0D1B2A] border-[#7EE7C6]/70"
	}
}

func isWebJSBook(slug string) bool {
	switch slug {
	case "html-for-beginners", "css-for-beginners", "javascript-for-web-development", "typescript-for-beginners", "nodejs-for-beginners":
		return true
	default:
		return false
	}
}

func catalogURL(category, sortBy string) string {
	if category == "" {
		category = "all"
	}
	if sortBy == "" {
		sortBy = "featured"
	}
	return fmt.Sprintf("/?category=%s&sort=%s", category, sortBy)
}

func navbarClasses(currentPath string) string {
	if currentPath == "/" {
		return "fixed top-0 left-0 right-0 z-40 transition-colors duration-200 bg-transparent border-b border-white/10"
	}
	return "sticky top-0 z-40 bg-[#0D1B2A]/95 backdrop-blur-md border-b border-white/[0.08] shadow-md"
}

func bookCardClasses(isBundle bool) string {
	base := "group relative rounded-2xl border bg-white overflow-hidden hover:shadow-lg hover:-translate-y-0.5 transition-all duration-200 flex flex-col focus:outline-none focus:ring-2 focus:ring-[#7EE7C6]"
	if isBundle {
		return base + " border-emerald-300 ring-1 ring-emerald-300/70 hover:border-emerald-400"
	}
	return base + " border-[#E2E8F0] hover:border-slate-300"
}
