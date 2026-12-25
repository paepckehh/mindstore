package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultsAndOverrides(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MINDSTORE_DB_DIR", dir)
	t.Setenv("BIND_ADDR", "127.0.0.1:9999")
	t.Setenv("OIDC_ISSUER", "")
	t.Setenv("OIDC_CLIENT_ID", "")
	t.Setenv("OIDC_REDIRECT_URL", "")
	t.Setenv("MINDSTORE_SESSION_KEY", "01234567890123456789012345678901")
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.BindAddr != "127.0.0.1:9999" || c.DBPath() != filepath.Join(dir, "mindstore.db") {
		t.Fatalf("unexpected: %+v", c)
	}
	if c.StoreDir != filepath.Join(dir, "store") || c.IdxDir != filepath.Join(dir, "idx") || c.DBBackupDir != filepath.Join(dir, "backup") {
		t.Fatalf("unexpected dirs: %+v", c)
	}
	if c.OIDCConfigured() || c.AgentConfigured() {
		t.Fatal("should not be configured")
	}
	if c.OIDCProviderName != "Authelia" {
		t.Fatalf("provider default: %q", c.OIDCProviderName)
	}
	if _, err := os.Stat(c.DBPath()); err == nil {
		t.Fatal("db should not exist yet")
	}
}

func TestInvalidConfig(t *testing.T) {
	t.Setenv("BIND_ADDR", "not-an-address")
	t.Setenv("MINDSTORE_SESSION_KEY", "short")
	if _, err := FromEnv(); err == nil {
		t.Fatal("expected bind error")
	}
	t.Setenv("BIND_ADDR", "127.0.0.1:7230")
	if _, err := FromEnv(); err == nil {
		t.Fatal("expected session key error")
	}
	t.Setenv("MINDSTORE_SESSION_KEY", "01234567890123456789012345678901")
	t.Setenv("BRAND_LOGO_URL", "::::")
	if _, err := FromEnv(); err == nil {
		t.Fatal("expected url error")
	}
}

func TestPersistedSessionKey(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MINDSTORE_DB_DIR", dir)
	t.Setenv("MINDSTORE_SESSION_KEY", "")
	t.Setenv("OIDC_CLIENT_SECRET", "")
	c1, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	c2, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if string(c1.SessionKey) != string(c2.SessionKey) || len(c1.SessionKey) != 32 {
		t.Fatal("session key not persisted")
	}
	fi, err := os.Stat(filepath.Join(dir, "session.key"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("session key perms: %v %v", fi, err)
	}
}

func TestOCRConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MINDSTORE_DB_DIR", dir)
	t.Setenv("MINDSTORE_SESSION_KEY", "01234567890123456789012345678901")
	t.Setenv("OPENAI_OCR_URL", "https://ocr.example.com/v1/")
	t.Setenv("OPENAI_OCR_TOKEN", "secret")
	t.Setenv("OPENAI_OCR_MODEL", "vision-1")
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if !c.OCRConfigured() || c.OCRURL != "https://ocr.example.com/v1" || c.OCRToken != "secret" || c.OCRModel != "vision-1" {
		t.Fatalf("ocr config: %+v", c)
	}
	t.Setenv("OPENAI_OCR_URL", "not-a-url")
	if _, err := FromEnv(); err == nil {
		t.Fatal("invalid OCR URL accepted")
	}
}
