package handlers

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

const (
	adminSessionCookieName = "dm_admin_session"
	adminSessionTTL        = 24 * time.Hour
)

type adminSessionPayload struct {
	Username string `json:"u"`
	Exp      int64  `json:"exp"`
}

func (s *Server) verifyAdminCredentials(username, password string) bool {
	if s.Config.AdminUsername == "" || s.Config.AdminPassword == "" {
		return false
	}
	// Hash both inputs to fixed length before constant-time comparison to avoid length leaks.
	userHash := sha256.Sum256([]byte(username))
	expectedUserHash := sha256.Sum256([]byte(s.Config.AdminUsername))
	userOK := subtle.ConstantTimeCompare(userHash[:], expectedUserHash[:]) == 1

	passHash := sha256.Sum256([]byte(password))
	expectedPassHash := sha256.Sum256([]byte(s.Config.AdminPassword))
	passOK := subtle.ConstantTimeCompare(passHash[:], expectedPassHash[:]) == 1

	return userOK && passOK
}

func (s *Server) signAdminSession(username string) (string, error) {
	payload := adminSessionPayload{
		Username: username,
		Exp:      time.Now().UTC().Add(adminSessionTTL).Unix(),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	encodedPayload := base64.RawURLEncoding.EncodeToString(raw)
	sig := s.computeSessionMAC(encodedPayload)
	return encodedPayload + "." + sig, nil
}

func (s *Server) computeSessionMAC(encodedPayload string) string {
	mac := hmac.New(sha256.New, []byte(s.Config.SessionSecret))
	mac.Write([]byte(encodedPayload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) readAdminSession(r *http.Request) (*adminSessionPayload, bool) {
	if s.Config.SessionSecret == "" {
		return nil, false
	}
	cookie, err := r.Cookie(adminSessionCookieName)
	if err != nil || cookie.Value == "" {
		return nil, false
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 2 {
		return nil, false
	}
	encodedPayload, providedSig := parts[0], parts[1]
	expectedSig := s.computeSessionMAC(encodedPayload)
	if !hmac.Equal([]byte(expectedSig), []byte(providedSig)) {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(encodedPayload)
	if err != nil {
		return nil, false
	}
	var payload adminSessionPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, false
	}
	if payload.Username == "" || time.Now().UTC().Unix() >= payload.Exp {
		return nil, false
	}
	return &payload, true
}

func (s *Server) setAdminSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookieName,
		Value:    token,
		Path:     "/admin",
		MaxAge:   int(adminSessionTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Config.IsHTTPS(),
	})
}

func (s *Server) clearAdminSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookieName,
		Value:    "",
		Path:     "/admin",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Config.IsHTTPS(),
	})
}

// RequireAdmin protects all /admin/* routes and redirects unauthenticated users to /admin/login.
func (s *Server) RequireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.readAdminSession(r); !ok {
			if isHTMX(r) {
				w.Header().Set("HX-Redirect", "/admin/login")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}
