package config

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Config holds all runtime configuration loaded from environment variables.
type Config struct {
	Env             string
	Port            string
	AppURL          string
	DatabasePath    string
	PrivateBooksDir string

	PaystackSecretKey string
	PaystackBaseURL   string

	ResendAPIKey    string
	ResendFromEmail string
	ResendBaseURL   string

	AdminUsername string
	AdminPassword string
	SessionSecret string
}

// Load reads an optional .env file (without overriding already-set env vars)
// and builds a validated Config struct.
func Load() (*Config, error) {
	_ = loadDotEnv(".env")

	envVal := getEnv("APP_ENV", "")
	if envVal == "" {
		envVal = getEnv("ENV", "development")
	}

	cfg := &Config{
		Env:               envVal,
		Port:              getEnv("PORT", "8080"),
		AppURL:            strings.TrimRight(getEnv("APP_URL", "http://localhost:8080"), "/"),
		DatabasePath:      getEnv("DATABASE_PATH", "./devmanuals.db"),
		PrivateBooksDir:   getEnv("PRIVATE_BOOKS_DIR", "./private_books"),
		PaystackSecretKey: strings.TrimSpace(os.Getenv("PAYSTACK_SECRET_KEY")),
		PaystackBaseURL:   strings.TrimRight(getEnv("PAYSTACK_BASE_URL", "https://api.paystack.co"), "/"),
		ResendAPIKey:      strings.TrimSpace(os.Getenv("RESEND_API_KEY")),
		ResendFromEmail:   getEnv("RESEND_FROM_EMAIL", "DevManuals <manuals@devmanuals.dev>"),
		ResendBaseURL:     strings.TrimRight(getEnv("RESEND_BASE_URL", "https://api.resend.com"), "/"),
		AdminUsername:     strings.TrimSpace(os.Getenv("ADMIN_USERNAME")),
		AdminPassword:     os.Getenv("ADMIN_PASSWORD"),
		SessionSecret:     strings.TrimSpace(os.Getenv("SESSION_SECRET")),
	}

	absBooksDir, err := filepath.Abs(cfg.PrivateBooksDir)
	if err != nil {
		return nil, fmt.Errorf("resolve PRIVATE_BOOKS_DIR: %w", err)
	}
	cfg.PrivateBooksDir = absBooksDir

	if cfg.IsProduction() {
		if cfg.PaystackSecretKey == "" || strings.Contains(strings.ToLower(cfg.PaystackSecretKey), "replace_with_your") {
			return nil, fmt.Errorf("a valid PAYSTACK_SECRET_KEY must be set in production")
		}
		if cfg.AdminUsername == "" || isWeakSecret(cfg.AdminPassword, 12) {
			return nil, fmt.Errorf("ADMIN_USERNAME and a strong ADMIN_PASSWORD (min 12 chars, non-default) must be set in production")
		}
		if isWeakSecret(cfg.SessionSecret, 32) {
			return nil, fmt.Errorf("a strong SESSION_SECRET (min 32 chars, non-default) must be set in production")
		}
	} else if cfg.SessionSecret == "" {
		// Ephemeral random secret for local development when SESSION_SECRET is unset.
		b := make([]byte, 32)
		if _, err := rand.Read(b); err == nil {
			cfg.SessionSecret = hex.EncodeToString(b)
		}
	}

	return cfg, nil
}

func isWeakSecret(val string, minLen int) bool {
	trimmed := strings.TrimSpace(val)
	if len(trimmed) < minLen {
		return true
	}
	lower := strings.ToLower(trimmed)
	weakTokens := []string{
		"change_me",
		"changeme",
		"replace_with",
		"example",
	}
	for _, w := range weakTokens {
		if strings.Contains(lower, w) {
			return true
		}
	}
	switch lower {
	case "password", "admin", "admin123", "123456", "12345678", "secret", "devmanuals":
		return true
	}
	return false
}

// IsProduction reports whether the server is running in production mode.
func (c *Config) IsProduction() bool {
	return strings.EqualFold(c.Env, "production") || strings.EqualFold(c.Env, "prod")
}

// IsHTTPS reports whether APP_URL uses HTTPS (used for Secure cookie flag and HSTS).
func (c *Config) IsHTTPS() bool {
	return strings.HasPrefix(strings.ToLower(c.AppURL), "https://")
}

func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// loadDotEnv parses simple KEY=VALUE lines from path if it exists.
// Existing environment variables always take precedence.
func loadDotEnv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
	return scanner.Err()
}
