package config

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Config struct {
	BindAddr         string
	DBDir            string
	DBBackupDir      string
	StoreDir         string
	IdxDir           string
	BrandName        string
	BrandCompanyName string
	BrandLogoURL     string
	BrandLogoDarkURL string
	BrandVendorURL   string
	LoginLine1       string
	LoginLine2       string
	LoginLine3       string
	OIDCIssuer       string
	OIDCClientID     string
	OIDCClientSecret string
	OIDCRedirectURL  string
	OIDCAdminGroup   string
	OIDCProviderName string
	SessionKey       []byte
	AgentURL         string
	AgentToken       string
	AgentModel       string
	OCRURL           string
	OCRToken         string
	OCRModel         string
	OCRLang          string
	Repo             string
	TrashTTL         time.Duration
	Debug            bool
}

func FromEnv() (*Config, error) {
	cwd, _ := os.Getwd()
	dbDir := env("MINDSTORE_DB_DIR", cwd)
	c := &Config{
		BindAddr:         env("BIND_ADDR", "127.0.0.1:7230"),
		DBDir:            dbDir,
		DBBackupDir:      env("MINDSTORE_DB_BACKUP_DIR", filepath.Join(dbDir, "backup")),
		StoreDir:         env("MINDSTORE_STORE_DIR", filepath.Join(dbDir, "store")),
		IdxDir:           env("MINDSTORE_IDX_DIR", filepath.Join(dbDir, "idx")),
		BrandName:        env("BRAND_NAME", "mindstore"),
		BrandCompanyName: os.Getenv("BRAND_COMPANY_NAME"),
		BrandLogoURL:     os.Getenv("BRAND_LOGO_URL"),
		BrandLogoDarkURL: os.Getenv("BRAND_LOGO_DARK_URL"),
		BrandVendorURL:   os.Getenv("BRAND_VENDOR_URL"),
		LoginLine1:       env("MINDSTORE_LOGIN_LINE1", "Willkommen im Mindstore."),
		LoginLine2:       env("MINDSTORE_LOGIN_LINE2", "Ein lebendiger Gedächtnisraum für das ganze Team."),
		LoginLine3:       env("MINDSTORE_LOGIN_LINE3", ""),
		OIDCIssuer:       strings.TrimRight(os.Getenv("OIDC_ISSUER"), "/"),
		OIDCClientID:     os.Getenv("OIDC_CLIENT_ID"),
		OIDCClientSecret: os.Getenv("OIDC_CLIENT_SECRET"),
		OIDCRedirectURL:  os.Getenv("OIDC_REDIRECT_URL"),
		OIDCAdminGroup:   os.Getenv("OIDC_ADMIN_GROUP"),
		OIDCProviderName: env("OIDC_PROVIDER_NAME", "Authelia"),
		AgentURL:         strings.TrimRight(os.Getenv("OPENAPI_AGENT_URL"), "/"),
		AgentToken:       os.Getenv("OPENAPI_AGENT_TOKEN"),
		AgentModel:       env("OPENAPI_AGENT_MODEL", "latest"),
		OCRURL:           strings.TrimRight(envFirst("OPENAI_OCR_URL", "OPENAI_OCR_BASE_URL"), "/"),
		OCRToken:         envFirst("OPENAI_OCR_TOKEN", "OPENAI_OCR_API_KEY"),
		OCRModel:         env("OPENAI_OCR_MODEL", "latest"),
		OCRLang:          os.Getenv("MINDSTORE_OCR_LANG"),
		Repo:             os.Getenv("MINDSTORE_REPO"),
		Debug:            os.Getenv("DEBUG") == "true" || os.Getenv("DEBUG") == "1",
	}
	if raw := strings.TrimSpace(os.Getenv("MINDSTORE_TRASH_TTL")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid MINDSTORE_TRASH_TTL %q: %w", raw, err)
		}
		c.TrashTTL = d
	}
	if host, _, err := net.SplitHostPort(c.BindAddr); err != nil || host == "" {
		return nil, fmt.Errorf("invalid BIND_ADDR %q", c.BindAddr)
	}
	for name, raw := range map[string]string{"OIDC_ISSUER": c.OIDCIssuer, "OIDC_REDIRECT_URL": c.OIDCRedirectURL, "BRAND_LOGO_URL": c.BrandLogoURL, "BRAND_LOGO_DARK_URL": c.BrandLogoDarkURL, "BRAND_VENDOR_URL": c.BrandVendorURL, "OPENAPI_AGENT_URL": c.AgentURL, "OPENAI_OCR_URL": c.OCRURL} {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return nil, fmt.Errorf("invalid %s %q", name, raw)
		}
	}
	if err := c.loadSessionKey(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) loadSessionKey() error {
	if v := strings.TrimSpace(os.Getenv("MINDSTORE_SESSION_KEY")); v != "" {
		if len(v) < 32 {
			return errors.New("MINDSTORE_SESSION_KEY must be at least 32 characters")
		}
		c.SessionKey = []byte(v)
		return nil
	}
	if c.OIDCClientSecret != "" {
		h := sha256.Sum256([]byte("mindstore-session:" + c.OIDCIssuer + ":" + c.OIDCClientSecret))
		c.SessionKey = h[:]
		return nil
	}
	keyPath := filepath.Join(c.DBDir, "session.key")
	if b, err := os.ReadFile(keyPath); err == nil && len(b) >= 32 {
		c.SessionKey = b[:32]
		return nil
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	if err := os.MkdirAll(c.DBDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(keyPath, key, 0o600); err != nil {
		return err
	}
	c.SessionKey = key
	return nil
}

func envFirst(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func (c *Config) DBPath() string { return filepath.Join(c.DBDir, "mindstore.db") }
func (c *Config) OIDCConfigured() bool {
	return c.OIDCIssuer != "" && c.OIDCClientID != "" && c.OIDCRedirectURL != ""
}
func (c *Config) AgentConfigured() bool { return c.AgentURL != "" }
func (c *Config) OCRConfigured() bool   { return c.OCRURL != "" }
func (c *Config) SecureCookies() bool   { return strings.HasPrefix(c.OIDCRedirectURL, "https://") }
func (c *Config) SessionKeyHex() string { return hex.EncodeToString(c.SessionKey) }
