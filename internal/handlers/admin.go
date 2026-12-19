package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"devmanuals/internal/db"
	"devmanuals/internal/models"
	"devmanuals/internal/views"
)

const (
	maxPDFUploadBytes = 50 << 20 // 50 MiB
	maxFormBodyBytes  = 1 << 20  // 1 MiB
)

var slugSanitizer = regexp.MustCompile(`[^a-z0-9-]+`)

// HandleAdminLoginPage serves GET /admin/login.
func (s *Server) HandleAdminLoginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.readAdminSession(r); ok {
		http.Redirect(w, r, "/admin", http.StatusSeeOther)
		return
	}
	s.render(w, r, http.StatusOK, views.AdminLoginPage("", s.Config.AdminUsername != "" && s.Config.AdminPassword != ""))
}

// HandleAdminLoginSubmit serves POST /admin/login.
func (s *Server) HandleAdminLoginSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		s.render(w, r, http.StatusBadRequest, views.AdminLoginPage("Invalid login request.", true))
		return
	}
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")

	if s.Config.AdminUsername == "" || s.Config.AdminPassword == "" {
		s.render(w, r, http.StatusServiceUnavailable, views.AdminLoginPage("Admin credentials are not configured in environment variables.", false))
		return
	}

	if !s.verifyAdminCredentials(username, password) {
		s.Logger.Warn("failed admin login attempt", "username", username)
		s.render(w, r, http.StatusUnauthorized, views.AdminLoginPage("Invalid username or password.", true))
		return
	}

	tok, err := s.signAdminSession(username)
	if err != nil {
		s.Logger.Error("sign admin session failed", "error", err)
		s.render(w, r, http.StatusInternalServerError, views.AdminLoginPage("Unable to create session.", true))
		return
	}

	s.setAdminSessionCookie(w, tok)
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

// HandleAdminLogout serves POST /admin/logout.
func (s *Server) HandleAdminLogout(w http.ResponseWriter, r *http.Request) {
	s.clearAdminSessionCookie(w)
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

// HandleAdminDashboard serves GET /admin with store stats and recent orders.
func (s *Server) HandleAdminDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	stats, err := db.GetAdminDashboardStats(ctx, s.DB)
	if err != nil {
		s.Logger.Error("admin stats failed", "error", err)
		http.Error(w, "Unable to load dashboard stats", http.StatusInternalServerError)
		return
	}

	recentOrders, err := db.ListOrders(ctx, s.DB, "all", 10)
	if err != nil {
		s.Logger.Error("admin recent orders failed", "error", err)
		http.Error(w, "Unable to load recent orders", http.StatusInternalServerError)
		return
	}

	s.render(w, r, http.StatusOK, views.AdminDashboardPage(views.AdminDashboardData{
		Stats:        stats,
		RecentOrders: recentOrders,
	}))
}

// HandleAdminBooks serves GET /admin/books listing all products (active and archived).
func (s *Server) HandleAdminBooks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	products, err := db.ListAllProducts(ctx, s.DB)
	if err != nil {
		s.Logger.Error("admin list products failed", "error", err)
		http.Error(w, "Unable to load catalog", http.StatusInternalServerError)
		return
	}

	rows := make([]models.AdminProductRow, 0, len(products))
	for _, p := range products {
		row := models.AdminProductRow{Product: p}
		if p.IsBundle {
			if n, err := db.CountBundleItems(ctx, s.DB, p.ID); err == nil {
				row.BundleSize = n
			}
		} else if p.FilePath != "" {
			if full, err := resolveSafeBookPath(s.Config.PrivateBooksDir, p.FilePath); err == nil {
				if info, err := os.Stat(full); err == nil && info.Mode().IsRegular() {
					row.PDFExists = true
				}
			}
		}
		if cnt, err := db.CountOrdersForProduct(ctx, s.DB, p.ID); err == nil {
			row.OrderCount = cnt
		}
		rows = append(rows, row)
	}

	s.render(w, r, http.StatusOK, views.AdminBooksPage(views.AdminBooksData{
		Rows:   rows,
		Notice: strings.TrimSpace(r.URL.Query().Get("notice")),
		Error:  strings.TrimSpace(r.URL.Query().Get("error")),
	}))
}

// HandleAdminBookNewPage serves GET /admin/books/new.
func (s *Server) HandleAdminBookNewPage(w http.ResponseWriter, r *http.Request) {
	allBooks := s.listSelectableBooks(r.Context(), "")
	s.render(w, r, http.StatusOK, views.AdminBookFormPage(views.AdminBookFormData{
		IsNew:         true,
		Product:       models.Product{IsActive: true},
		AllBooks:      allBooks,
		SelectedBooks: map[string]bool{},
	}))
}

// HandleAdminBookCreate serves POST /admin/books/new.
func (s *Server) HandleAdminBookCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission", http.StatusBadRequest)
		return
	}

	parsed, selectedIDs, errMsg := parseProductForm(r, true)
	if errMsg != "" {
		s.render(w, r, http.StatusBadRequest, views.AdminBookFormPage(views.AdminBookFormData{
			IsNew:         true,
			Product:       parsed,
			AllBooks:      s.listSelectableBooks(ctx, ""),
			SelectedBooks: selectedIDs,
			ErrorMsg:      errMsg,
		}))
		return
	}

	id, err := generateID("prod")
	if err != nil {
		http.Error(w, "Unable to generate ID", http.StatusInternalServerError)
		return
	}
	parsed.ID = id

	var filePathArg sql.NullString
	if !parsed.IsBundle && parsed.FilePath != "" {
		filePathArg = sql.NullString{String: parsed.FilePath, Valid: true}
	}
	var pageCountArg sql.NullInt64
	if parsed.PageCount != nil && *parsed.PageCount > 0 {
		pageCountArg = sql.NullInt64{Int64: int64(*parsed.PageCount), Valid: true}
	}

	isBundleInt, isActiveInt := 0, 0
	if parsed.IsBundle {
		isBundleInt = 1
	}
	if parsed.IsActive {
		isActiveInt = 1
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO products (id, slug, title, subtitle, description, price_kobo, is_bundle, file_path, page_count, is_active, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, parsed.ID, parsed.Slug, parsed.Title, parsed.Subtitle, parsed.Description,
		parsed.PriceKobo, isBundleInt, filePathArg, pageCountArg, isActiveInt, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		msg := "Unable to create product."
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			msg = "A book or bundle with that slug already exists."
		}
		s.render(w, r, http.StatusBadRequest, views.AdminBookFormPage(views.AdminBookFormData{
			IsNew:         true,
			Product:       parsed,
			AllBooks:      s.listSelectableBooks(ctx, ""),
			SelectedBooks: selectedIDs,
			ErrorMsg:      msg,
		}))
		return
	}

	if parsed.IsBundle {
		if err := replaceBundleItemsTx(ctx, tx, parsed.ID, selectedIDs); err != nil {
			s.Logger.Error("save bundle items failed", "error", err)
			http.Error(w, "Unable to save bundle items", http.StatusInternalServerError)
			return
		}
	}

	if err := tx.Commit(); err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/admin/books?notice="+url.QueryEscape("Created \""+parsed.Title+"\"."), http.StatusSeeOther)
}

// HandleAdminBookEditPage serves GET /admin/books/{id}/edit.
func (s *Server) HandleAdminBookEditPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	product, err := db.GetProductByID(ctx, s.DB, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	selected, _ := db.ListBundleBookIDs(ctx, s.DB, product.ID)
	pdfExists := false
	if !product.IsBundle && product.FilePath != "" {
		if full, err := resolveSafeBookPath(s.Config.PrivateBooksDir, product.FilePath); err == nil {
			if info, err := os.Stat(full); err == nil && info.Mode().IsRegular() {
				pdfExists = true
			}
		}
	}
	orderCount, _ := db.CountOrdersForProduct(ctx, s.DB, product.ID)

	s.render(w, r, http.StatusOK, views.AdminBookFormPage(views.AdminBookFormData{
		IsNew:         false,
		Product:       *product,
		AllBooks:      s.listSelectableBooks(ctx, product.ID),
		SelectedBooks: selected,
		PDFExists:     pdfExists,
		OrderCount:    orderCount,
		Notice:        strings.TrimSpace(r.URL.Query().Get("notice")),
		ErrorMsg:      strings.TrimSpace(r.URL.Query().Get("error")),
	}))
}

// HandleAdminBookUpdate serves POST /admin/books/{id}/edit.
func (s *Server) HandleAdminBookUpdate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	existing, err := db.GetProductByID(ctx, s.DB, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission", http.StatusBadRequest)
		return
	}

	parsed, selectedIDs, errMsg := parseProductForm(r, false)
	parsed.ID = existing.ID
	parsed.Slug = existing.Slug
	parsed.IsBundle = existing.IsBundle
	if parsed.FilePath == "" {
		parsed.FilePath = existing.FilePath
	}

	if errMsg != "" {
		s.render(w, r, http.StatusBadRequest, views.AdminBookFormPage(views.AdminBookFormData{
			IsNew:         false,
			Product:       parsed,
			AllBooks:      s.listSelectableBooks(ctx, existing.ID),
			SelectedBooks: selectedIDs,
			ErrorMsg:      errMsg,
		}))
		return
	}

	var pageCountArg sql.NullInt64
	if parsed.PageCount != nil && *parsed.PageCount > 0 {
		pageCountArg = sql.NullInt64{Int64: int64(*parsed.PageCount), Valid: true}
	}
	isActiveInt := 0
	if parsed.IsActive {
		isActiveInt = 1
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
		UPDATE products
		SET title = ?, subtitle = ?, description = ?, price_kobo = ?, page_count = ?, is_active = ?
		WHERE id = ?
	`, parsed.Title, parsed.Subtitle, parsed.Description, parsed.PriceKobo, pageCountArg, isActiveInt, existing.ID)
	if err != nil {
		s.Logger.Error("update product failed", "id", existing.ID, "error", err)
		http.Error(w, "Unable to update product", http.StatusInternalServerError)
		return
	}

	if existing.IsBundle {
		if err := replaceBundleItemsTx(ctx, tx, existing.ID, selectedIDs); err != nil {
			s.Logger.Error("update bundle items failed", "id", existing.ID, "error", err)
			http.Error(w, "Unable to update bundle mappings", http.StatusInternalServerError)
			return
		}
	}

	if err := tx.Commit(); err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/admin/books/"+existing.ID+"/edit?notice="+url.QueryEscape("Changes saved."), http.StatusSeeOther)
}

// HandleAdminBookUploadPDF serves POST /admin/books/{id}/upload-pdf.
// Validates %PDF- magic bytes, sanitizes the filename, and writes atomically inside PRIVATE_BOOKS_DIR.
func (s *Server) HandleAdminBookUploadPDF(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	product, err := db.GetProductByID(ctx, s.DB, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if product.IsBundle {
		http.Redirect(w, r, "/admin/books/"+id+"/edit?error="+url.QueryEscape("Bundles do not have a single PDF file."), http.StatusSeeOther)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxPDFUploadBytes)
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		http.Redirect(w, r, "/admin/books/"+id+"/edit?error="+url.QueryEscape("Upload too large or invalid multipart form (max 50 MB)."), http.StatusSeeOther)
		return
	}

	file, header, err := r.FormFile("pdf")
	if err != nil {
		http.Redirect(w, r, "/admin/books/"+id+"/edit?error="+url.QueryEscape("Please select a PDF file to upload."), http.StatusSeeOther)
		return
	}
	defer file.Close()

	// Validate PDF magic bytes (%PDF-).
	magic := make([]byte, 5)
	n, err := io.ReadFull(file, magic)
	if err != nil || n < 5 || !bytes.Equal(magic, []byte("%PDF-")) {
		http.Redirect(w, r, "/admin/books/"+id+"/edit?error="+url.QueryEscape("Uploaded file is not a valid PDF (missing %PDF- header)."), http.StatusSeeOther)
		return
	}

	// Sanitize target filename strictly from slug (or existing safe file_path).
	filename := sanitizePDFFilename(product.Slug)
	if header != nil && strings.TrimSpace(product.FilePath) != "" {
		if _, err := resolveSafeBookPath(s.Config.PrivateBooksDir, product.FilePath); err == nil {
			filename = filepath.Base(product.FilePath)
		}
	}
	targetPath, err := resolveSafeBookPath(s.Config.PrivateBooksDir, filename)
	if err != nil {
		http.Redirect(w, r, "/admin/books/"+id+"/edit?error="+url.QueryEscape("Invalid destination filename."), http.StatusSeeOther)
		return
	}

	// Guard against replacing a symlink that escapes PRIVATE_BOOKS_DIR.
	if _, statErr := os.Lstat(targetPath); statErr == nil {
		if err := ensureWithinBase(s.Config.PrivateBooksDir, targetPath); err != nil {
			s.Logger.Warn("blocked symlink overwrite attempt in PDF upload", "product_id", product.ID, "error", err)
			http.Redirect(w, r, "/admin/books/"+id+"/edit?error="+url.QueryEscape("Invalid destination path."), http.StatusSeeOther)
			return
		}
	}

	if err := os.MkdirAll(s.Config.PrivateBooksDir, 0o750); err != nil {
		http.Error(w, "Unable to access PRIVATE_BOOKS_DIR", http.StatusInternalServerError)
		return
	}

	tmpFile, err := os.CreateTemp(s.Config.PrivateBooksDir, ".upload-*.tmp")
	if err != nil {
		s.Logger.Error("create temp pdf file failed", "error", err)
		http.Error(w, "Unable to store PDF", http.StatusInternalServerError)
		return
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		_ = tmpFile.Close()
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(magic); err != nil {
		http.Error(w, "Unable to write PDF", http.StatusInternalServerError)
		return
	}
	if _, err := io.Copy(tmpFile, file); err != nil {
		http.Error(w, "Unable to write PDF", http.StatusInternalServerError)
		return
	}
	if err := tmpFile.Chmod(0o640); err != nil {
		s.Logger.Warn("chmod uploaded pdf failed", "error", err)
	}
	if err := tmpFile.Close(); err != nil {
		http.Error(w, "Unable to finalize PDF", http.StatusInternalServerError)
		return
	}

	if err := os.Rename(tmpPath, targetPath); err != nil {
		s.Logger.Error("rename uploaded pdf failed", "error", err)
		http.Error(w, "Unable to save PDF", http.StatusInternalServerError)
		return
	}
	cleanupTmp = false

	if _, err := s.DB.ExecContext(ctx, `UPDATE products SET file_path = ? WHERE id = ?`, filename, product.ID); err != nil {
		s.Logger.Error("update product file_path failed", "id", product.ID, "error", err)
		http.Error(w, "Unable to update database record", http.StatusInternalServerError)
		return
	}

	s.Logger.Info("admin uploaded book PDF", "product_id", product.ID, "file", filename)
	http.Redirect(w, r, "/admin/books/"+id+"/edit?notice="+url.QueryEscape("PDF uploaded as "+filename+"."), http.StatusSeeOther)
}

// HandleAdminBookDelete serves POST /admin/books/{id}/delete.
// Soft-deletes (is_active = 0) if the product has existing orders; otherwise deletes cleanly.
func (s *Server) HandleAdminBookDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	defer func() { _ = tx.Rollback() }()

	var title string
	if err := tx.QueryRowContext(ctx, `SELECT title FROM products WHERE id = ?`, id).Scan(&title); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	var orderCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders WHERE product_id = ?`, id).Scan(&orderCount); err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	var notice string
	if orderCount > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE products SET is_active = 0 WHERE id = ?`, id); err != nil {
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}
		notice = fmt.Sprintf("Archived \"%s\" because it has %d existing order(s).", title, orderCount)
	} else {
		if _, err := tx.ExecContext(ctx, `DELETE FROM products WHERE id = ?`, id); err != nil {
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}
		notice = fmt.Sprintf("Deleted \"%s\".", title)
	}

	if err := tx.Commit(); err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/admin/books?notice="+url.QueryEscape(notice), http.StatusSeeOther)
}

// HandleAdminOrders serves GET /admin/orders with status filtering and token lists.
func (s *Server) HandleAdminOrders(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	statusFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	if statusFilter != "paid" && statusFilter != "pending" && statusFilter != "failed" {
		statusFilter = "all"
	}

	orders, err := db.ListOrders(ctx, s.DB, statusFilter, 200)
	if err != nil {
		s.Logger.Error("admin list orders failed", "error", err)
		http.Error(w, "Unable to load orders", http.StatusInternalServerError)
		return
	}

	for i := range orders {
		if orders[i].Order.Status == models.OrderStatusPaid {
			toks, err := db.ListAllTokensForOrder(ctx, s.DB, orders[i].Order.ID, s.Config.AppURL)
			if err == nil {
				orders[i].Tokens = toks
			}
		}
	}

	s.render(w, r, http.StatusOK, views.AdminOrdersPage(views.AdminOrdersData{
		Orders:       orders,
		StatusFilter: statusFilter,
		Notice:       strings.TrimSpace(r.URL.Query().Get("notice")),
		Error:        strings.TrimSpace(r.URL.Query().Get("error")),
	}))
}

// HandleAdminOrderResend serves POST /admin/orders/{id}/resend.
func (s *Server) HandleAdminOrderResend(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orderID := r.PathValue("id")

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	defer func() { _ = tx.Rollback() }()

	var order models.Order
	var product models.Product
	var isBundle int
	var pageCount sql.NullInt64
	err = tx.QueryRowContext(ctx, `
		SELECT o.id, o.paystack_reference, o.product_id, o.buyer_name, o.buyer_email, o.amount_kobo, o.status,
		       p.id, p.slug, p.title, p.is_bundle, p.page_count
		FROM orders o
		JOIN products p ON p.id = o.product_id
		WHERE o.id = ?
	`, orderID).Scan(
		&order.ID, &order.PaystackReference, &order.ProductID, &order.BuyerName, &order.BuyerEmail, &order.AmountKobo, &order.Status,
		&product.ID, &product.Slug, &product.Title, &isBundle, &pageCount,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if order.Status != models.OrderStatusPaid {
		http.Redirect(w, r, "/admin/orders?error="+url.QueryEscape("Only paid orders can receive fresh download links."), http.StatusSeeOther)
		return
	}
	product.IsBundle = isBundle == 1

	links, err := s.mintTokensTx(ctx, tx, order.ID, &product, 24*time.Hour, 3)
	if err != nil {
		s.Logger.Error("admin resend mint tokens failed", "order_id", order.ID, "error", err)
		http.Error(w, "Unable to mint fresh tokens", http.StatusInternalServerError)
		return
	}

	if err := tx.Commit(); err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	if err := s.Email.SendOrderLinks(ctx, order.BuyerEmail, order.BuyerName, order.PaystackReference, product.Title, order.AmountKobo, links, true); err != nil {
		s.Logger.Error("admin resend email failed", "order_id", order.ID, "error", err)
		http.Redirect(w, r, "/admin/orders?error="+url.QueryEscape("Fresh tokens created, but email failed to send. Check server logs."), http.StatusSeeOther)
		return
	}

	http.Redirect(w, r, "/admin/orders?notice="+url.QueryEscape("Fresh 24h links sent to "+order.BuyerEmail+"."), http.StatusSeeOther)
}

// HandleAdminTokenRevoke serves POST /admin/tokens/{id}/revoke.
func (s *Server) HandleAdminTokenRevoke(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tokenID := r.PathValue("id")
	expiredAt := time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339)

	res, err := s.DB.ExecContext(ctx, `UPDATE download_tokens SET expires_at = ? WHERE id = ?`, expiredAt, tokenID)
	if err != nil {
		s.Logger.Error("revoke token failed", "token_id", tokenID, "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		http.NotFound(w, r)
		return
	}

	http.Redirect(w, r, "/admin/orders?notice="+url.QueryEscape("Download token revoked immediately."), http.StatusSeeOther)
}

func (s *Server) listSelectableBooks(ctx context.Context, excludeID string) []models.Product {
	all, err := db.ListAllProducts(ctx, s.DB)
	if err != nil {
		return nil
	}
	var out []models.Product
	for _, p := range all {
		if !p.IsBundle && p.ID != excludeID {
			out = append(out, p)
		}
	}
	return out
}

func parseProductForm(r *http.Request, isNew bool) (models.Product, map[string]bool, string) {
	var p models.Product
	p.Title = strings.TrimSpace(r.FormValue("title"))
	p.Subtitle = strings.TrimSpace(r.FormValue("subtitle"))
	p.Description = strings.TrimSpace(r.FormValue("description"))
	p.IsBundle = r.FormValue("is_bundle") == "on" || r.FormValue("is_bundle") == "1"
	p.IsActive = r.FormValue("is_active") == "on" || r.FormValue("is_active") == "1"

	selected := make(map[string]bool)
	for _, bid := range r.Form["bundle_book_ids"] {
		bid = strings.TrimSpace(bid)
		if bid != "" {
			selected[bid] = true
		}
	}

	if isNew {
		rawSlug := strings.ToLower(strings.TrimSpace(r.FormValue("slug")))
		if rawSlug == "" {
			rawSlug = strings.ToLower(p.Title)
		}
		rawSlug = strings.ReplaceAll(rawSlug, " ", "-")
		rawSlug = slugSanitizer.ReplaceAllString(rawSlug, "")
		rawSlug = strings.Trim(rawSlug, "-")
		p.Slug = rawSlug
		if p.Slug == "" {
			return p, selected, "Please provide a valid URL slug."
		}
		if !p.IsBundle {
			p.FilePath = sanitizePDFFilename(p.Slug)
		}
	}

	if p.Title == "" || p.Subtitle == "" || p.Description == "" {
		return p, selected, "Title, subtitle, and description are required."
	}

	priceStr := strings.ReplaceAll(strings.TrimSpace(r.FormValue("price_naira")), ",", "")
	priceFloat, err := strconv.ParseFloat(priceStr, 64)
	if err != nil || priceFloat <= 0 {
		return p, selected, "Price in Naira must be a positive number."
	}
	p.PriceKobo = int64(priceFloat*100 + 0.5)
	if p.PriceKobo <= 0 {
		return p, selected, "Price in Naira must be greater than zero."
	}

	pageStr := strings.TrimSpace(r.FormValue("page_count"))
	if pageStr != "" {
		pc, err := strconv.Atoi(pageStr)
		if err != nil || pc <= 0 {
			return p, selected, "Page count must be blank or a positive integer."
		}
		p.PageCount = &pc
	}

	return p, selected, ""
}

func replaceBundleItemsTx(ctx context.Context, tx *sql.Tx, bundleID string, selected map[string]bool) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM bundle_items WHERE bundle_id = ?`, bundleID); err != nil {
		return err
	}
	if len(selected) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO bundle_items (bundle_id, book_id) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for bookID := range selected {
		if _, err := stmt.ExecContext(ctx, bundleID, bookID); err != nil {
			return err
		}
	}
	return nil
}

func sanitizePDFFilename(slug string) string {
	clean := slugSanitizer.ReplaceAllString(strings.ToLower(slug), "")
	clean = strings.Trim(clean, "-")
	if clean == "" {
		clean = "manual"
	}
	return clean + ".pdf"
}
