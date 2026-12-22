// Package filestore implements the content-addressed BLAKE3-512 object store.
package filestore

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/zeebo/blake3"
)

type Sum [64]byte

func (s Sum) IsZero() bool {
	for _, b := range s {
		if b != 0 {
			return false
		}
	}
	return true
}

func (s Sum) Hex() string { return hex.EncodeToString(s[:]) }

func (s Sum) MarshalText() ([]byte, error) { return []byte(s.Hex()), nil }

func (s *Sum) UnmarshalText(b []byte) error {
	v, err := ParseHex(string(b))
	if err != nil {
		return err
	}
	*s = v
	return nil
}

func ParseHex(v string) (Sum, error) {
	var s Sum
	if len(v) != 128 {
		return s, fmt.Errorf("invalid digest length %d", len(v))
	}
	_, err := hex.Decode(s[:], []byte(v))
	return s, err
}

func SumBytes(b []byte) Sum {
	h := blake3.New()
	_, _ = h.Write(b)
	return finishSum(h)
}

func finishSum(h *blake3.Hasher) Sum {
	var s Sum
	_, _ = h.Digest().Read(s[:])
	return s
}

type Store struct {
	root string
	tmp  string
}

func New(root string) (*Store, error) {
	if root == "" {
		return nil, errors.New("filestore root is empty")
	}
	s := &Store{root: root, tmp: filepath.Join(root, "tmp")}
	if err := os.MkdirAll(s.tmp, 0o755); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Root() string { return s.root }

func (s *Store) Path(sum Sum) string {
	h := sum.Hex()
	return filepath.Join(s.root, h[:2], h)
}

// Put streams r into a temporary file while hashing, fsyncs and atomically
// renames it to its digest path. Existing objects are deduplicated.
func (s *Store) Put(r io.Reader) (Sum, int64, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Sum{}, 0, err
	}
	tmpName := filepath.Join(s.tmp, hex.EncodeToString(id[:]))
	f, err := os.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return Sum{}, 0, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = f.Close()
			_ = os.Remove(tmpName)
		}
	}()
	h := blake3.New()
	n, err := io.Copy(io.MultiWriter(f, h), r)
	if err != nil {
		return Sum{}, 0, err
	}
	if err := f.Sync(); err != nil {
		return Sum{}, 0, err
	}
	if err := f.Close(); err != nil {
		return Sum{}, 0, err
	}
	sum := finishSum(h)
	dst := s.Path(sum)
	if _, err := os.Stat(dst); err == nil {
		return sum, n, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return Sum{}, 0, err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		if _, statErr := os.Stat(dst); statErr == nil {
			return sum, n, nil
		}
		return Sum{}, 0, err
	}
	keep = true
	return sum, n, nil
}

func (s *Store) PutBytes(b []byte) (Sum, int64, error) {
	return s.Put(bytes.NewReader(b))
}

func (s *Store) Open(sum Sum) (*os.File, error) {
	if sum.IsZero() {
		return nil, fs.ErrNotExist
	}
	return os.Open(s.Path(sum))
}

func (s *Store) Exists(sum Sum) bool {
	if sum.IsZero() {
		return false
	}
	_, err := os.Stat(s.Path(sum))
	return err == nil
}

func (s *Store) Size(sum Sum) (int64, error) {
	if sum.IsZero() {
		return 0, fs.ErrNotExist
	}
	st, err := os.Stat(s.Path(sum))
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

func (s *Store) ReadAll(sum Sum, max int64) ([]byte, error) {
	f, err := s.Open(sum)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if max > 0 {
		return io.ReadAll(io.LimitReader(f, max+1))
	}
	return io.ReadAll(f)
}

func (s *Store) Verify(sum Sum) error {
	f, err := s.Open(sum)
	if err != nil {
		return err
	}
	defer f.Close()
	h := blake3.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := finishSum(h)
	if got != sum {
		return fmt.Errorf("digest mismatch: expected %s, got %s", sum.Hex(), got.Hex())
	}
	return nil
}

type ScrubReport struct {
	Damaged []string `json:"damaged"`
	Missing []string `json:"missing"`
	Orphan  []string `json:"orphan"`
	Checked int      `json:"checked"`
}

// Scrub walks the store and reports damaged, missing and orphaned objects.
// It never repairs or deletes anything.
func (s *Store) Scrub(known []Sum) ScrubReport {
	var rep ScrubReport
	knownSet := make(map[Sum]bool, len(known))
	for _, k := range known {
		if !k.IsZero() {
			knownSet[k] = true
		}
	}
	found := map[Sum]bool{}
	var mu sync.Mutex
	var files []string
	_ = filepath.WalkDir(s.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(s.root, path)
		if strings.HasPrefix(rel, "tmp"+string(filepath.Separator)) {
			return nil
		}
		files = append(files, path)
		return nil
	})
	workers := runtime.GOMAXPROCS(0)
	if workers > 8 {
		workers = 8
	}
	if workers < 1 {
		workers = 1
	}
	jobs := make(chan string)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for path := range jobs {
				rel, _ := filepath.Rel(s.root, path)
				parts := strings.Split(filepath.ToSlash(rel), "/")
				name := parts[len(parts)-1]
				sum, err := ParseHex(name)
				mu.Lock()
				rep.Checked++
				mu.Unlock()
				if err != nil {
					mu.Lock()
					rep.Damaged = append(rep.Damaged, rel)
					mu.Unlock()
					continue
				}
				err = s.verifyPath(path, sum)
				mu.Lock()
				found[sum] = true
				if err != nil {
					rep.Damaged = append(rep.Damaged, rel)
				} else if !knownSet[sum] {
					rep.Orphan = append(rep.Orphan, rel)
				}
				mu.Unlock()
			}
		}()
	}
	for _, f := range files {
		jobs <- f
	}
	close(jobs)
	wg.Wait()
	for k := range knownSet {
		if !found[k] {
			rep.Missing = append(rep.Missing, k.Hex())
		}
	}
	return rep
}

func (s *Store) verifyPath(path string, want Sum) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := blake3.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := finishSum(h)
	if got != want {
		return errors.New("digest mismatch")
	}
	return nil
}
