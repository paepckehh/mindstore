// Package idxstore stores per-node supplemental search text as sharded UUID-named
// files. Layout mirrors the content-addressed store: <root>/<first 2 hex>/<uuid>.idx.
package idxstore

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

type Store struct {
	root string
	tmp  string
}

func New(root string) (*Store, error) {
	if root == "" {
		return nil, errors.New("idxstore root is empty")
	}
	s := &Store{root: root, tmp: filepath.Join(root, "tmp")}
	if err := os.MkdirAll(s.tmp, 0o755); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Root() string { return s.root }

func (s *Store) Path(id uuid.UUID) string {
	name := id.String()
	return filepath.Join(s.root, name[:2], name+".idx")
}

func (s *Store) Put(id uuid.UUID, data []byte) error {
	if id == uuid.Nil {
		return errors.New("idxstore: nil node id")
	}
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmpName := filepath.Join(s.tmp, hex.EncodeToString(rnd[:]))
	f, err := os.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			_ = f.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	dst := s.Path(id)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	keep = true
	return nil
}

func (s *Store) Read(id uuid.UUID) ([]byte, error) {
	if id == uuid.Nil {
		return nil, fs.ErrNotExist
	}
	return os.ReadFile(s.Path(id))
}

func (s *Store) Exists(id uuid.UUID) bool {
	if id == uuid.Nil {
		return false
	}
	_, err := os.Stat(s.Path(id))
	return err == nil
}

func (s *Store) Delete(id uuid.UUID) error {
	if id == uuid.Nil {
		return nil
	}
	err := os.Remove(s.Path(id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
