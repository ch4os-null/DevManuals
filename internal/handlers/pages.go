package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"devmanuals/internal/db"
	"devmanuals/internal/models"
	"devmanuals/internal/views"
)

// HandleHome serves GET / with the editorial storefront highlighting the 5-book bundle
// and listing all 7 individual books grouped by track.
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

	var data views.HomePageData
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
			continue
		}

		meta := models.GetBookMeta(p.Slug)
		switch meta.Track {
		case "python":
			data.PythonBooks = append(data.PythonBooks, p)
		default:
			data.WebJSBooks = append(data.WebJSBooks, p)
		}
	}

	s.render(w, r, http.StatusOK, views.HomePage(data))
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
	} else if bundle, err := db.GetProductBySlug(ctx, s.DB, "web-js-5-book-bundle"); err == nil {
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
