package config

import (
	"testing"
	"time"
)

func TestTrashTTLEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MINDSTORE_DB_DIR", dir)
	t.Setenv("MINDSTORE_SESSION_KEY", "01234567890123456789012345678901")
	t.Setenv("MINDSTORE_TRASH_TTL", "72h")
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.TrashTTL != 72*time.Hour {
		t.Fatalf("TrashTTL = %v", c.TrashTTL)
	}

	t.Setenv("MINDSTORE_TRASH_TTL", "-1s")
	c, err = FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.TrashTTL >= 0 {
		t.Fatalf("disable sentinel lost: %v", c.TrashTTL)
	}

	t.Setenv("MINDSTORE_TRASH_TTL", "bogus")
	if _, err := FromEnv(); err == nil {
		t.Fatal("invalid MINDSTORE_TRASH_TTL accepted")
	}
}
