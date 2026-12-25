package filestore

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestPutDedupeAndVerify(t *testing.T) {
	t.Parallel()
	fs, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sum, n, err := fs.PutBytes([]byte("hello mindstore"))
	if err != nil || n != 15 {
		t.Fatalf("put: %d %v", n, err)
	}
	if got := SumBytes([]byte("hello mindstore")); got != sum {
		t.Fatalf("digest mismatch")
	}
	h := sum.Hex()
	if p := fs.Path(sum); p != filepath.Join(fs.Root(), h[:2], h) {
		t.Fatalf("unexpected sharded path %q", p)
	}
	sum2, _, err := fs.Put(bytes.NewReader([]byte("hello mindstore")))
	if err != nil || sum2 != sum {
		t.Fatalf("dedupe mismatch: %v", err)
	}
	if err := fs.Verify(sum); err != nil {
		t.Fatalf("verify: %v", err)
	}
	b, err := fs.ReadAll(sum, 0)
	if err != nil || string(b) != "hello mindstore" {
		t.Fatalf("readall: %q %v", b, err)
	}
	if !fs.Exists(sum) {
		t.Fatal("exists false")
	}
}

func TestScrubDetectsDamageMissingOrphan(t *testing.T) {
	t.Parallel()
	fs, _ := New(t.TempDir())
	known, _, _ := fs.PutBytes([]byte("known"))
	missing, _, _ := fs.PutBytes([]byte("missing"))
	orphan, _, _ := fs.PutBytes([]byte("orphan"))
	// damage known (same length overwrite)
	if err := os.WriteFile(fs.Path(known), []byte("KNOWN"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(fs.Path(missing)); err != nil {
		t.Fatal(err)
	}
	rep := fs.Scrub([]Sum{known, missing})
	if len(rep.Damaged) != 1 || len(rep.Missing) != 1 || len(rep.Orphan) != 1 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if rep.Checked != 2 {
		t.Fatalf("checked = %d", rep.Checked)
	}
	_ = orphan
}

func TestConcurrentPuts(t *testing.T) {
	t.Parallel()
	fs, _ := New(t.TempDir())
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, _, err := fs.PutBytes([]byte{byte(i), byte(i >> 1), 7}); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
