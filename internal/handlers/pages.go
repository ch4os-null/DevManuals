package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"devmanuals/internal/db"
	"devmanuals/internal/models"
	"devmanuals/internal/views"
)

// HandleHome serves GET / with the dark-hero + light-catalog DevManuals storefront.
// Supports optional HTMX category filtering and sorting via query parameters:
// ?category=all|bundle|html-css|javascript|typescript|nodejs|python&sort=featured|price_asc|price_desc
func (s *Server) HandleHome(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	ctx := r.Context()
	products, err := db.ListActiveProducts(ctx, s.DB)
	if err != nil {
		s.Logger.Error("list active products failed", "error", err)
		http.Error(w, "Unable to load catalog", http.StatusInternalServerError)
		return
	}

	category := normalizeCategory(r.URL.Query().Get("category"))
	sortBy := normalizeSort(r.URL.Query().Get("sort"))

	var data views.HomePageData
	data.Category = category
	data.Sort = sortBy

	// Compute bundle savings directly from SQLite bundle_items.
	for i := range products {
		p := products[i]
		if p.IsBundle {
			bundleCopy := p
			data.Bundle = &bundleCopy
			books, err := db.ListBundleBooks(ctx, s.DB, p.ID)
			if err != nil {
				s.Logger.Error("list bundle books failed", "bundle_id", p.ID, "error", err)
				http.Error(w, "Unable to load bundle", http.StatusInternalServerError)
				return
			}
			data.BundleBooks = books
			var sum int64
			for _, b := range books {
				sum += b.PriceKobo
			}
			data.BundleValue = sum
			if sum > p.PriceKobo {
				data.SavingsKobo = sum - p.PriceKobo
			}
			break
		}
	}

	// Filter products according to the selected category pill.
	filtered := make([]models.Product, 0, len(products))
	for _, p := range products {
		if matchesCategory(p, category) {
			filtered = append(filtered, p)
		}
	}

	// Sort products (featured preserves bundle-first catalog order: 01/DM .. 08/DM).
	switch sortBy {
	case "price_asc":
		sort.SliceStable(filtered, func(i, j int) bool {
			return filtered[i].PriceKobo < filtered[j].PriceKobo
		})
	case "price_desc":
		sort.SliceStable(filtered, func(i, j int) bool {
			return filtered[i].PriceKobo > filtered[j].PriceKobo
		})
	}
	data.CatalogItems = filtered

	if isHTMX(r) && r.Header.Get("HX-Target") == "catalog-content" {
		s.render(w, r, http.StatusOK, views.CatalogSection(data))
		return
	}

	s.render(w, r, http.StatusOK, views.HomePage(data))
}

func normalizeCategory(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "bundle", "html-css", "javascript", "typescript", "nodejs", "python":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "all"
	}
}

func normalizeSort(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "price_asc", "price_desc":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "featured"
	}
}

func matchesCategory(p models.Product, category string) bool {
	switch category {
	case "all":
		return true
	case "bundle":
		return p.IsBundle
	case "html-css":
		return p.Slug == "html-for-beginners" || p.Slug == "css-for-beginners"
	case "javascript":
		return p.Slug == "javascript-for-web-development"
	case "typescript":
		return p.Slug == "typescript-for-beginners"
	case "nodejs":
		return p.Slug == "nodejs-for-beginners"
	case "python":
		return p.Slug == "general-python-for-programming" || p.Slug == "python-for-web-development"
	default:
		return true
	}
}

// HandleBookDetail serves GET /books/{slug} with book details and direct HTMX checkout form.
func (s *Server) HandleBookDetail(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if slug == "" {
		http.NotFound(w, r)
		return
	}

	ctx := r.Context()
	product, err := db.GetProductBySlug(ctx, s.DB, slug)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		s.Logger.Error("get product by slug failed", "slug", slug, "error", err)
		http.Error(w, "Unable to load book", http.StatusInternalServerError)
		return
	}

	data := views.BookPageData{
		Product: *product,
		Meta:    models.GetBookMeta(product.Slug),
	}

	if product.IsBundle {
		books, err := db.ListBundleBooks(ctx, s.DB, product.ID)
		if err != nil {
			s.Logger.Error("list bundle books failed", "bundle_id", product.ID, "error", err)
			http.Error(w, "Unable to load bundle details", http.StatusInternalServerError)
			return
		}
		data.BundleBooks = books
		var sum int64
		for _, b := range books {
			sum += b.PriceKobo
		}
		if sum > product.PriceKobo {
			data.SavingsKobo = sum - product.PriceKobo
		}
	} else if bundle, err := db.GetProductBySlug(ctx, s.DB, "web-development-fundamentals-5-in-1-edition"); err == nil {
		data.BundleRef = bundle
		if books, err := db.ListBundleBooks(ctx, s.DB, bundle.ID); err == nil {
			var sum int64
			for _, b := range books {
				sum += b.PriceKobo
			}
			if sum > bundle.PriceKobo {
				data.SavingsKobo = sum - bundle.PriceKobo
			}
		}
	}

	s.render(w, r, http.StatusOK, views.BookPage(data))
}

// HandleHealth serves GET /health and verifies SQLite connectivity.
func (s *Server) HandleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	if err := s.DB.PingContext(ctx); err != nil {
		s.Logger.Error("health check sqlite ping failed", "error", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status": "error",
			"db":     "unreachable",
		})
		return
	}

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status": "ok",
		"db":     "ok",
	})
}
