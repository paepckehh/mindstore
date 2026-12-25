package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"

	"paepcke.de/mindstore/internal/idxstore"
)

//go:embed schema.sql
var schemaSQL string

var DefaultSpaceID = uuid.UUID{15: 1}

type migration struct {
	version int
	apply   func(tx *sql.Tx) error
}

var migrations = []migration{
	{version: 2, apply: func(tx *sql.Tx) error {
		if _, err := tx.Exec(`ALTER TABLE nodes ADD COLUMN index_text BLOB`); err != nil {
			return err
		}
		_, err := tx.Exec(`CREATE VIRTUAL TABLE node_fts USING fts5(
			node_id UNINDEXED,
			space_id UNINDEXED,
			title,
			subtitle,
			body,
			index_text,
			tokenize = 'unicode61 remove_diacritics 2'
		)`)
		return err
	}},
	{version: 3, apply: func(tx *sql.Tx) error {
		_, err := tx.Exec(`ALTER TABLE blobs ADD COLUMN encoding TEXT NOT NULL DEFAULT ''`)
		return err
	}},
	{version: 4, apply: func(tx *sql.Tx) error {
		if _, err := tx.Exec(`ALTER TABLE nodes DROP COLUMN index_text`); err != nil {
			return err
		}
		_, err := tx.Exec(`ALTER TABLE nodes ADD COLUMN has_index_text INTEGER NOT NULL DEFAULT 0 CHECK (has_index_text IN (0, 1))`)
		return err
	}},
}

type spaceSlot struct {
	img atomic.Pointer[Image]
}

type Store struct {
	path     string
	idx      *idxstore.Store
	writerDB *sql.DB
	readerDB *sql.DB
	writer   *Writer
	closed   atomic.Bool

	slotsMu sync.RWMutex
	slots   map[uuid.UUID]*spaceSlot

	pubMu     sync.RWMutex
	publisher func(space uuid.UUID, changes []Change)
	listeners []func(space uuid.UUID, changes []Change)

	maint maintState
}

func Open(path string, idxRoot ...string) (*Store, error) {
	if path == "" {
		return nil, errors.New("database path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	writerDB, err := openPool(path, true)
	if err != nil {
		return nil, err
	}
	if err := writerDB.Ping(); err != nil {
		_ = writerDB.Close()
		return nil, fmt.Errorf("open writer: %w", err)
	}
	readerDB, err := openPool(path, false)
	if err != nil {
		_ = writerDB.Close()
		return nil, err
	}
	if err := readerDB.Ping(); err != nil {
		_ = writerDB.Close()
		_ = readerDB.Close()
		return nil, fmt.Errorf("open reader: %w", err)
	}
	root := ""
	if len(idxRoot) > 0 {
		root = idxRoot[0]
	}
	if root == "" {
		root = filepath.Join(filepath.Dir(path), "idx")
	}
	idxs, err := idxstore.New(root)
	if err != nil {
		_ = writerDB.Close()
		_ = readerDB.Close()
		return nil, fmt.Errorf("open idx store: %w", err)
	}
	st := &Store{
		path:     path,
		idx:      idxs,
		writerDB: writerDB,
		readerDB: readerDB,
		slots:    map[uuid.UUID]*spaceSlot{},
	}
	if err := st.migrate(); err != nil {
		_ = writerDB.Close()
		_ = readerDB.Close()
		return nil, err
	}
	if err := st.seed(); err != nil {
		_ = writerDB.Close()
		_ = readerDB.Close()
		return nil, err
	}
	if err := st.loadAllImages(); err != nil {
		_ = writerDB.Close()
		_ = readerDB.Close()
		return nil, err
	}
	st.writer = newWriter(st)
	return st, nil
}

func openPool(path string, writer bool) (*sql.DB, error) {
	pragmas := []string{
		"_pragma=journal_mode(WAL)",
		"_pragma=foreign_keys(1)",
		"_pragma=busy_timeout(5000)",
		"_pragma=mmap_size(268435456)",
	}
	if writer {
		pragmas = append(pragmas,
			"_pragma=synchronous(FULL)",
			"_pragma=cache_size(-131072)",
			"_pragma=wal_autocheckpoint(1000)",
			"_txlock=immediate",
		)
	} else {
		pragmas = append(pragmas, "_pragma=cache_size(-32768)")
	}
	dsn := "file:" + filepath.ToSlash(path) + "?" + joinQuery(pragmas)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if writer {
		db.SetMaxOpenConns(1)
	} else {
		db.SetMaxOpenConns(4)
	}
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(0)
	return db, nil
}

func joinQuery(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += "&"
		}
		out += p
	}
	return out
}

func (s *Store) migrate() error {
	if _, err := s.writerDB.Exec(schemaSQL); err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	var version int
	err := s.writerDB.QueryRow(`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		version = 1
		if _, err := s.writerDB.Exec(`INSERT INTO meta(key, value) VALUES('schema_version', 1)`); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	for _, m := range migrations {
		if m.version <= version {
			continue
		}
		tx, err := s.writerDB.Begin()
		if err != nil {
			return err
		}
		if err := m.apply(tx); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %d: %w", m.version, err)
		}
		if _, err := tx.Exec(`UPDATE meta SET value = ? WHERE key = 'schema_version'`, m.version); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		version = m.version
	}
	return nil
}

func (s *Store) seed() error {
	now := time.Now().UTC().UnixNano()
	_, err := s.writerDB.Exec(`INSERT INTO spaces(id, name, created_at, created_by) VALUES(?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
		DefaultSpaceID[:], "Start", now, "system")
	return err
}

func (s *Store) loadAllImages() error {
	rows, err := s.readerDB.Query(`SELECT id FROM spaces`)
	if err != nil {
		return err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			rows.Close()
			return err
		}
		id, err := uuid.FromBytes(b)
		if err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, id := range ids {
		img, err := loadImage(context.Background(), s.readerDB, id)
		if err != nil {
			return err
		}
		s.slot(id).img.Store(img)
	}
	return nil
}

func (s *Store) slot(space uuid.UUID) *spaceSlot {
	s.slotsMu.RLock()
	sl := s.slots[space]
	s.slotsMu.RUnlock()
	if sl != nil {
		return sl
	}
	s.slotsMu.Lock()
	defer s.slotsMu.Unlock()
	sl = s.slots[space]
	if sl == nil {
		sl = &spaceSlot{}
		s.slots[space] = sl
	}
	return sl
}

func (s *Store) reloadSpace(space uuid.UUID) error {
	img, err := loadImage(context.Background(), s.readerDB, space)
	if err != nil {
		return err
	}
	s.slot(space).img.Store(img)
	return nil
}

func (s *Store) Image(space uuid.UUID) *Image {
	s.slotsMu.RLock()
	sl := s.slots[space]
	s.slotsMu.RUnlock()
	if sl == nil {
		return nil
	}
	return sl.img.Load()
}

func (s *Store) Node(space, id uuid.UUID) (*Node, bool) {
	img := s.Image(space)
	if img == nil {
		return nil, false
	}
	n, ok := img.Nodes[id]
	return n, ok
}

func (s *Store) SetPublisher(fn func(space uuid.UUID, changes []Change)) {
	s.pubMu.Lock()
	s.publisher = fn
	s.pubMu.Unlock()
}

// AddChangeListener registers a non-blocking observer called after commit and
// image swap. Listeners must not write to the store synchronously.
func (s *Store) AddChangeListener(fn func(space uuid.UUID, changes []Change)) {
	if fn == nil {
		return
	}
	s.pubMu.Lock()
	s.listeners = append(s.listeners, fn)
	s.pubMu.Unlock()
}

func (s *Store) publish(space uuid.UUID, changes []Change) {
	if len(changes) == 0 {
		return
	}
	s.pubMu.RLock()
	fn := s.publisher
	listeners := append([]func(space uuid.UUID, changes []Change){}, s.listeners...)
	s.pubMu.RUnlock()
	if fn != nil {
		fn(space, changes)
	}
	for _, l := range listeners {
		l(space, changes)
	}
}

func (s *Store) Do(ctx context.Context, op *Op) error {
	fut := s.writer.Enqueue(op)
	return fut.Wait(ctx)
}

func (s *Store) Enqueue(op *Op) *Future {
	return s.writer.Enqueue(op)
}

func (s *Store) Flush(ctx context.Context) error { return s.writer.Flush(ctx) }

func (s *Store) Close() error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	if s.writer != nil {
		s.writer.Close()
	}
	_ = s.readerDB.Close()
	return s.writerDB.Close()
}

func (s *Store) Path() string { return s.path }

func (s *Store) IdxRoot() string {
	if s.idx == nil {
		return ""
	}
	return s.idx.Root()
}

func (s *Store) ListSpaces(ctx context.Context) ([]*Space, error) {
	rows, err := s.readerDB.QueryContext(ctx, `SELECT id, name, created_at, created_by FROM spaces ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Space
	for rows.Next() {
		sp, err := scanSpace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

func (s *Store) GetSpace(ctx context.Context, id uuid.UUID) (*Space, error) {
	row := s.readerDB.QueryRowContext(ctx, `SELECT id, name, created_at, created_by FROM spaces WHERE id = ?`, id[:])
	sp, err := scanSpace(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return sp, err
}

type scanner interface{ Scan(...any) error }

func scanSpace(sc scanner) (*Space, error) {
	var id []byte
	var name, by string
	var created int64
	if err := sc.Scan(&id, &name, &created, &by); err != nil {
		return nil, err
	}
	uid, err := uuid.FromBytes(id)
	if err != nil {
		return nil, err
	}
	return &Space{ID: uid, Name: name, CreatedAt: time.Unix(0, created).UTC(), CreatedBy: by}, nil
}

func (s *Store) ListBlobs(ctx context.Context) ([]Sum, error) {
	rows, err := s.readerDB.QueryContext(ctx, `SELECT hash FROM blobs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Sum
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		var sum Sum
		if len(b) == len(sum) {
			copy(sum[:], b)
			out = append(out, sum)
		}
	}
	return out, rows.Err()
}

func sumBytes(s Sum) []byte {
	if s.IsZero() {
		return nil
	}
	return append([]byte(nil), s[:]...)
}

func sumFromBytes(b []byte) Sum {
	var s Sum
	if len(b) == len(s) {
		copy(s[:], b)
	}
	return s
}

func (s *Store) BlobMeta(ctx context.Context, hash Sum) (int64, string, error) {
	info, err := s.BlobInfo(ctx, hash)
	if err != nil {
		return 0, "", err
	}
	return info.Size, info.MediaType, nil
}
