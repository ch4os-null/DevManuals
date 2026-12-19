package handlers

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"devmanuals/internal/db"
)

// HandleDownload serves GET /downloads/{token}.
// It validates expiry and download limits in a SQLite transaction, strictly prevents
// path traversal outside PRIVATE_BOOKS_DIR, increments download_count, and streams the PDF.
func (s *Server) HandleDownload(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PathValue("token"))
	if token == "" || len(token) > 256 {
		http.NotFound(w, r)
		return
	}

	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.Logger.Error("begin download tx failed", "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	defer func() { _ = tx.Rollback() }()

	var (
		tokenID       string
		slug          string
		filePath      string
		isBundle      int
		maxDownloads  int
		downloadCount int
		expiresAtRaw  string
	)
	err = tx.QueryRowContext(ctx, `
		SELECT dt.id, p.slug, COALESCE(p.file_path, ''), p.is_bundle,
		       dt.max_downloads, dt.download_count, dt.expires_at
		FROM download_tokens dt
		JOIN products p ON p.id = dt.product_id
		WHERE dt.token = ?
	`, token).Scan(
		&tokenID, &slug, &filePath, &isBundle,
		&maxDownloads, &downloadCount, &expiresAtRaw,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "Download link not found.", http.StatusNotFound)
			return
		}
		s.Logger.Error("lookup download token failed", "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	expiresAt := db.ParseSQLiteTime(expiresAtRaw)
	if expiresAt.IsZero() || !time.Now().UTC().Before(expiresAt) {
		http.Error(w, "This download link has expired. Use the Resend Link page to request a fresh one.", http.StatusGone)
		return
	}

	if downloadCount >= maxDownloads {
		http.Error(w, "This download link has reached its maximum download limit. Use the Resend Link page to request a fresh one.", http.StatusGone)
		return
	}

	if isBundle == 1 || strings.TrimSpace(filePath) == "" {
		http.Error(w, "File unavailable for this item.", http.StatusNotFound)
		return
	}

	safeFullPath, err := resolveSafeBookPath(s.Config.PrivateBooksDir, filePath)
	if err != nil {
		s.Logger.Warn("blocked unsafe book file path", "slug", slug, "file_path", filePath, "error", err)
		http.Error(w, "Invalid file path.", http.StatusForbidden)
		return
	}

	// Open the file BEFORE committing the counter increment so missing PDFs don't waste a user's download.
	f, err := os.Open(safeFullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.Logger.Error("book PDF missing from PRIVATE_BOOKS_DIR", "slug", slug, "path", safeFullPath)
			http.Error(w, "The PDF file for this manual is temporarily unavailable. Please contact support.", http.StatusNotFound)
			return
		}
		s.Logger.Error("open book PDF failed", "slug", slug, "error", err)
		http.Error(w, "Unable to read manual file.", http.StatusInternalServerError)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "File unavailable.", http.StatusNotFound)
		return
	}

	// Verify resolved symlink target also stays strictly inside PRIVATE_BOOKS_DIR.
	if err := ensureWithinBase(s.Config.PrivateBooksDir, safeFullPath); err != nil {
		s.Logger.Warn("blocked symlink escape from PRIVATE_BOOKS_DIR", "slug", slug, "error", err)
		http.Error(w, "Invalid file path.", http.StatusForbidden)
		return
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE download_tokens
		SET download_count = download_count + 1
		WHERE id = ? AND download_count < max_downloads
	`, tokenID)
	if err != nil {
		s.Logger.Error("increment download count failed", "token_id", tokenID, "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if affected, _ := res.RowsAffected(); affected != 1 {
		http.Error(w, "This download link has reached its maximum download limit.", http.StatusGone)
		return
	}

	if err := tx.Commit(); err != nil {
		s.Logger.Error("commit download tx failed", "token_id", tokenID, "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	downloadName := sanitizeDownloadFilename(slug) + ".pdf"
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, downloadName))
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, private")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))

	if _, err := io.Copy(w, f); err != nil {
		s.Logger.Warn("stream PDF interrupted", "slug", slug, "error", err)
	}
}

// resolveSafeBookPath cleans relName and guarantees the resulting absolute path sits strictly inside baseDir.
func resolveSafeBookPath(baseDir, relName string) (string, error) {
	if strings.ContainsRune(relName, '\x00') {
		return "", errors.New("null byte in filename")
	}
	trimmed := strings.TrimSpace(relName)
	if trimmed == "" {
		return "", errors.New("empty filename")
	}
	// Reject absolute POSIX/Windows paths and drive prefixes across all OSes.
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) || filepath.IsAbs(trimmed) || filepath.VolumeName(trimmed) != "" {
		return "", errors.New("absolute or rooted path rejected")
	}
	// Normalize Windows-style separators on Linux/macOS and vice versa before checking traversal segments.
	normalized := strings.ReplaceAll(trimmed, `\`, "/")
	for _, part := range strings.Split(normalized, "/") {
		if part == ".." {
			return "", errors.New("parent path traversal rejected")
		}
	}

	cleanBase, err := filepath.Abs(filepath.Clean(baseDir))
	if err != nil {
		return "", err
	}
	cleanRel := filepath.Clean(filepath.FromSlash(normalized))
	if filepath.IsAbs(cleanRel) || cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", errors.New("absolute or parent path rejected")
	}
	candidate, err := filepath.Abs(filepath.Join(cleanBase, cleanRel))
	if err != nil {
		return "", err
	}

	rel, err := filepath.Rel(cleanBase, candidate)
	if err != nil {
		return "", err
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("path escapes PRIVATE_BOOKS_DIR")
	}

	return candidate, nil
}

// ensureWithinBase verifies symlink-resolved paths remain inside baseDir.
func ensureWithinBase(baseDir, fullPath string) error {
	resolvedBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		// If baseDir doesn't exist yet or cannot be eval'd, rely on lexical check already performed.
		return err
	}
	resolvedTarget, err := filepath.EvalSymlinks(fullPath)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(resolvedBase, resolvedTarget)
	if err != nil {
		return err
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return errors.New("resolved symlink escapes PRIVATE_BOOKS_DIR")
	}
	return nil
}

func sanitizeDownloadFilename(slug string) string {
	var b strings.Builder
	for _, r := range slug {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "devmanuals-guide"
	}
	return b.String()
}
