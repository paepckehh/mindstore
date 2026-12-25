package idxstore

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func TestPutReadDeleteShardedPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.MustParse("ab123456-7890-4abc-8def-1234567890ab")
	if err := st.Put(id, []byte("index text")); err != nil {
		t.Fatal(err)
	}
	p := st.Path(id)
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		t.Fatal(err)
	}
	if rel != filepath.Join("ab", id.String()+".idx") {
		t.Fatalf("unexpected path %q", rel)
	}
	if !st.Exists(id) {
		t.Fatal("exists false")
	}
	raw, err := st.Read(id)
	if err != nil || string(raw) != "index text" {
		t.Fatalf("read: %q %v", raw, err)
	}
	if err := st.Put(id, []byte("updated text")); err != nil {
		t.Fatal(err)
	}
	raw, err = st.Read(id)
	if err != nil || string(raw) != "updated text" {
		t.Fatalf("update: %q %v", raw, err)
	}
	if err := st.Delete(id); err != nil {
		t.Fatal(err)
	}
	if st.Exists(id) {
		t.Fatal("exists after delete")
	}
	if err := st.Delete(id); err != nil {
		t.Fatalf("delete missing: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "tmp"))
	if len(entries) != 0 {
		t.Fatalf("tmp not cleaned: %v", entries)
	}
}

func TestConcurrentPuts(t *testing.T) {
	t.Parallel()
	st, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := uuid.New()
			payload := []byte(strings.Repeat(string(rune('a'+i%26)), 64))
			if err := st.Put(id, payload); err != nil {
				errs <- err
				return
			}
			raw, err := st.Read(id)
			if err == nil && string(raw) != string(payload) {
				err = os.ErrInvalid
			}
			if err != nil {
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

func TestNilIDRejected(t *testing.T) {
	t.Parallel()
	st, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Put(uuid.Nil, []byte("x")); err == nil {
		t.Fatal("nil id accepted")
	}
	if st.Exists(uuid.Nil) {
		t.Fatal("nil id exists")
	}
	if _, err := st.Read(uuid.Nil); !os.IsNotExist(err) {
		t.Fatalf("read nil: %v", err)
	}
}
