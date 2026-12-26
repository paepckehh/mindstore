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
	{version: 5, apply: func(tx *sql.Tx) error {
		now := time.Now().UTC().UnixNano()
		rows, err := tx.Query(`SELECT id, created_by FROM nodes WHERE parent_id IS NULL`)
		if err != nil {
			return err
		}
		type rootRow struct {
			id      []byte
			creator string
		}
		var roots []rootRow
		for rows.Next() {
			var r rootRow
			if err := rows.Scan(&r.id, &r.creator); err != nil {
				rows.Close()
				return err
			}
			roots = append(roots, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, r := range roots {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO node_acl(node_id, principal, permission, granted_by, granted_at) VALUES(?,?,?,?,?)`,
				r.id, PrincipalPublic, PermView, "system", now); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT OR IGNORE INTO node_acl(node_id, principal, permission, granted_by, granted_at) VALUES(?,?,?,?,?)`,
				r.id, PrincipalAuthenticated, PermModify, "system", now); err != nil {
				return err
			}
			if email, err := NormalizeEmail(r.creator); err == nil {
				if _, err := tx.Exec(`INSERT OR IGNORE INTO node_acl(node_id, principal, permission, granted_by, granted_at) VALUES(?,?,?,?,?)`,
					r.id, principalUserPrefix+email, PermAdmin, "system", now); err != nil {
					return err
				}
			}
		}
		trows, err := tx.Query(`SELECT id, payload FROM trash`)
		if err != nil {
			return err
		}
		type trashRow struct {
			id      []byte
			payload []byte
		}
		var trs []trashRow
		for trows.Next() {
			var r trashRow
			if err := trows.Scan(&r.id, &r.payload); err != nil {
				trows.Close()
				return err
			}
			trs = append(trs, r)
		}
		if err := trows.Err(); err != nil {
			trows.Close()
			return err
		}
		trows.Close()
		for _, r := range trs {
			p, err := decodeTrashPayload(r.payload)
			if err != nil || p.ACL != nil {
				continue
			}
			creator := ""
			for i := range p.Nodes {
				if p.Nodes[i].ID == p.RootID {
					creator = p.Nodes[i].CreatedBy
					break
				}
			}
			if creator == "" && len(p.Nodes) > 0 {
				creator = p.Nodes[0].CreatedBy
			}
			p.RootCreatedBy = creator
			p.ACL = []ACLEntry{{Principal: PrincipalPublic, Permission: PermView}, {Principal: PrincipalAuthenticated, Permission: PermModify}}
			if email, err := NormalizeEmail(creator); err == nil {
				p.ACL = append(p.ACL, ACLEntry{Principal: principalUserPrefix + email, Permission: PermAdmin})
			}
			raw, err := encodeTrashPayload(p)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE trash SET payload = ? WHERE id = ?`, raw, r.id); err != nil {
				return err
			}
		}
		return nil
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

	lists atomic.Pointer[listSnapshot]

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
	if err := st.reloadLists(); err != nil {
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

func (s *Store) loadLists() (*listSnapshot, error) {
	rows, err := s.readerDB.Query(`SELECT id, name, created_at, created_by, updated_at, updated_by FROM user_lists ORDER BY lower(name) ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	snap := &listSnapshot{ByID: map[uuid.UUID]*UserList{}}
	for rows.Next() {
		var idB []byte
		var name, createdBy, updatedBy string
		var createdAt, updatedAt int64
		if err := rows.Scan(&idB, &name, &createdAt, &createdBy, &updatedAt, &updatedBy); err != nil {
			rows.Close()
			return nil, err
		}
		id, err := uuid.FromBytes(idB)
		if err != nil {
			rows.Close()
			return nil, err
		}
		u := &UserList{
			ID: id, Name: name, CreatedAt: time.Unix(0, createdAt).UTC(), CreatedBy: createdBy,
			UpdatedAt: time.Unix(0, updatedAt).UTC(), UpdatedBy: updatedBy, Members: []string{},
		}
		snap.ByID[id] = u
		snap.Ordered = append(snap.Ordered, u)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	mrows, err := s.readerDB.Query(`SELECT list_id, email FROM user_list_members ORDER BY list_id, email`)
	if err != nil {
		return nil, err
	}
	for mrows.Next() {
		var idB []byte
		var email string
		if err := mrows.Scan(&idB, &email); err != nil {
			mrows.Close()
			return nil, err
		}
		id, err := uuid.FromBytes(idB)
		if err != nil {
			mrows.Close()
			return nil, err
		}
		if u := snap.ByID[id]; u != nil {
			u.Members = append(u.Members, email)
		}
	}
	if err := mrows.Err(); err != nil {
		mrows.Close()
		return nil, err
	}
	mrows.Close()
	return snap, nil
}

func (s *Store) reloadLists() error {
	snap, err := s.loadLists()
	if err != nil {
		return err
	}
	s.lists.Store(snap)
	return nil
}

func (s *Store) ListUserLists(ctx context.Context) ([]*UserList, error) {
	snap := s.lists.Load()
	if snap == nil {
		return []*UserList{}, nil
	}
	out := make([]*UserList, len(snap.Ordered))
	copy(out, snap.Ordered)
	return out, nil
}

func (s *Store) GetUserList(ctx context.Context, id uuid.UUID) (*UserList, error) {
	snap := s.lists.Load()
	if snap == nil {
		return nil, ErrNotFound
	}
	l := snap.ByID[id]
	if l == nil {
		return nil, ErrNotFound
	}
	return l, nil
}

func (s *Store) ACLPermission(entries []ACLEntry, rootCreator, actor string, admin bool) Permission {
	return EvalACL(entries, rootCreator, actor, admin, s.lists.Load())
}

func (s *Store) RootPermission(space, root uuid.UUID, actor string, admin bool) Permission {
	img := s.Image(space)
	if img == nil {
		return PermNone
	}
	rootNode, ok := img.Nodes[root]
	if !ok || rootNode.Parent != uuid.Nil {
		return PermNone
	}
	return EvalACL(img.ACL[root], rootNode.CreatedBy, actor, admin, s.lists.Load())
}

func (s *Store) NodePermission(space, nodeID uuid.UUID, actor string, admin bool) (uuid.UUID, Permission) {
	img := s.Image(space)
	if img == nil {
		return uuid.Nil, PermNone
	}
	root := img.RootOf(nodeID)
	if root == uuid.Nil {
		return uuid.Nil, PermNone
	}
	rootNode, ok := img.Nodes[root]
	if !ok {
		return root, PermNone
	}
	return root, EvalACL(img.ACL[root], rootNode.CreatedBy, actor, admin, s.lists.Load())
}
