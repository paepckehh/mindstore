package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"

	"paepcke.de/mindstore/internal/filestore"
)

func testStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "mindstore.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return st, ctx
}

func mustCreate(t *testing.T, st *Store, ctx context.Context, op *Op) *Node {
	t.Helper()
	if op.Space == uuid.Nil {
		op.Space = DefaultSpaceID
	}
	if op.Type == 0 {
		op.Type = OpCreateNode
	}
	if op.Actor == "" {
		op.Actor = "alice@example.com"
	}
	if op.Title == "" {
		op.Title = "Node"
	}
	if err := st.Do(ctx, op); err != nil {
		t.Fatalf("create: %v", err)
	}
	if op.ResultNode == nil {
		t.Fatalf("create: no result node")
	}
	return op.ResultNode
}

func TestOpenSeedAndImage(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	spaces, err := st.ListSpaces(ctx)
	if err != nil || len(spaces) != 1 {
		t.Fatalf("spaces: %v %v", spaces, err)
	}
	if spaces[0].ID != DefaultSpaceID || spaces[0].Name != "Start" {
		t.Fatalf("unexpected default space: %+v", spaces[0])
	}
	if img := st.Image(DefaultSpaceID); img == nil || len(img.Nodes) != 0 {
		t.Fatalf("expected empty image")
	}
	root := mustCreate(t, st, ctx, &Op{Title: "Root"})
	if root.Depth != 1 || root.Pos != 1 || root.Parent != uuid.Nil {
		t.Fatalf("unexpected root: %+v", root)
	}
	child := mustCreate(t, st, ctx, &Op{Parent: root.ID, Title: "Child", Subtitle: "sub", Kind: KindMarkdown})
	if child.Depth != 2 || child.Pos != 1 {
		t.Fatalf("unexpected child: %+v", child)
	}
	r, ok := st.Node(DefaultSpaceID, root.ID)
	if !ok || r.ChildCount != 1 {
		t.Fatalf("image not updated after commit: %+v %v", r, ok)
	}
}

func TestCreateLimitsAndPositions(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	root := mustCreate(t, st, ctx, &Op{Title: "R"})
	for i := 1; i <= 3; i++ {
		n := mustCreate(t, st, ctx, &Op{Parent: root.ID, Title: "C", Pos: 1})
		if n.Pos != 1 {
			t.Fatalf("expected pos 1, got %d", n.Pos)
		}
	}
	img := st.Image(DefaultSpaceID)
	kids := img.Kids(root.ID)
	for i, k := range kids {
		if k.Pos != uint16(i+1) {
			t.Fatalf("positions not gapless: %+v", kids)
		}
		if k.Title == "C" && i == 0 && k.CreatedAt.IsZero() {
			t.Fatalf("missing timestamp")
		}
	}

	// fill to the root cap in one batch; the next one fails cleanly.
	futs := make([]*Future, 0, MaxRoots)
	for i := 0; i < MaxRoots-1; i++ {
		op := &Op{Type: OpCreateNode, Space: DefaultSpaceID, Actor: "alice@example.com", Title: "root", Kind: KindPlain}
		futs = append(futs, st.Enqueue(op))
	}
	for _, f := range futs {
		if err := f.Wait(ctx); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if got := len(st.Image(DefaultSpaceID).Roots); got != MaxRoots {
		t.Fatalf("expected %d roots, got %d", MaxRoots, got)
	}
	if err := st.Do(ctx, &Op{Type: OpCreateNode, Space: DefaultSpaceID, Actor: "alice@example.com", Title: "overflow"}); !errors.Is(err, ErrLimit) {
		t.Fatalf("expected root limit, got %v", err)
	}
}

func TestDepthLimit(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	ids := make([]uuid.UUID, MaxDepth+1)
	for i := range ids {
		ids[i] = uuid.New()
	}
	ops := make([]*Op, 0, len(ids))
	for i := range ids {
		op := &Op{Type: OpCreateNode, Space: DefaultSpaceID, NodeID: ids[i], Actor: "alice@example.com", Title: "level"}
		if i > 0 {
			op.Parent = ids[i-1]
		}
		ops = append(ops, op)
	}
	futs := make([]*Future, 0, len(ops))
	for _, op := range ops {
		futs = append(futs, st.Enqueue(op))
	}
	var lastErr error
	for i, f := range futs {
		err := f.Wait(ctx)
		if i < MaxDepth && err != nil {
			t.Fatalf("level %d failed: %v", i+1, err)
		}
		if i == MaxDepth {
			lastErr = err
		}
	}
	if !errors.Is(lastErr, ErrLimit) {
		t.Fatalf("expected depth limit on 256th level, got %v", lastErr)
	}
}

func TestMoveReorderCycleAndDepth(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	a := mustCreate(t, st, ctx, &Op{Title: "A"})
	b := mustCreate(t, st, ctx, &Op{Title: "B"})
	c := mustCreate(t, st, ctx, &Op{Title: "C"})
	a1 := mustCreate(t, st, ctx, &Op{Parent: a.ID, Title: "A1"})
	a2 := mustCreate(t, st, ctx, &Op{Parent: a.ID, Title: "A2"})

	// reorder A from 1 to 3
	move := &Op{Type: OpMoveNode, Space: DefaultSpaceID, NodeID: a.ID, Pos: 3, Actor: "alice@example.com"}
	if err := st.Do(ctx, move); err != nil {
		t.Fatalf("reorder: %v", err)
	}
	img := st.Image(DefaultSpaceID)
	roots := img.Roots
	if len(roots) != 3 || roots[0].ID != b.ID || roots[1].ID != c.ID || roots[2].ID != a.ID {
		t.Fatalf("bad reorder: %v %v %v", roots[0].Title, roots[1].Title, roots[2].Title)
	}
	for i, r := range roots {
		if r.Pos != uint16(i+1) {
			t.Fatalf("root positions not gapless")
		}
	}

	// move A under B (with existing child a1,a2 depth shifts)
	mv := &Op{Type: OpMoveNode, Space: DefaultSpaceID, NodeID: a.ID, Parent: b.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, mv); err != nil {
		t.Fatalf("move: %v", err)
	}
	img = st.Image(DefaultSpaceID)
	if got := img.Nodes[a.ID]; got.Parent != b.ID || got.Depth != 2 || got.Pos != 1 {
		t.Fatalf("unexpected moved node: %+v", got)
	}
	if got := img.Nodes[a1.ID]; got.Depth != 3 {
		t.Fatalf("descendant depth not updated: %+v", got)
	}
	if got := img.Nodes[a2.ID]; got.Depth != 3 {
		t.Fatalf("descendant depth not updated: %+v", got)
	}
	if got := img.Nodes[b.ID]; got.ChildCount != 1 {
		t.Fatalf("target child_count: %+v", got)
	}
	if got := img.Nodes[c.ID]; got.ChildCount != 0 {
		t.Fatalf("c should have no children")
	}

	// cycle: move B under A1
	cyc := &Op{Type: OpMoveNode, Space: DefaultSpaceID, NodeID: b.ID, Parent: a1.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, cyc); !errors.Is(err, ErrCycle) {
		t.Fatalf("expected cycle error, got %v", err)
	}
	// self
	self := &Op{Type: OpMoveNode, Space: DefaultSpaceID, NodeID: b.ID, Parent: b.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, self); !errors.Is(err, ErrCycle) {
		t.Fatalf("expected self cycle error, got %v", err)
	}
	// move to root
	root := &Op{Type: OpMoveNode, Space: DefaultSpaceID, NodeID: a.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, root); err != nil {
		t.Fatalf("move to root: %v", err)
	}
	img = st.Image(DefaultSpaceID)
	if got := img.Nodes[a.ID]; got.Depth != 1 || got.Parent != uuid.Nil {
		t.Fatalf("move to root failed: %+v", got)
	}
	if got := img.Nodes[a1.ID]; got.Depth != 2 {
		t.Fatalf("descendant depth after root move: %+v", got)
	}
}

func TestUpdateBookmarkAndBlobRefcounts(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	fs, err := filestore.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sum, _, err := fs.PutBytes([]byte("# hello"))
	if err != nil {
		t.Fatal(err)
	}
	n := mustCreate(t, st, ctx, &Op{Title: "md", Kind: KindMarkdown, Content: sum, ContentSize: 7, ContentMediaType: "text/markdown"})
	if n.Content != sum {
		t.Fatalf("content not stored")
	}
	var refcount int
	if err := st.readerDB.QueryRow(`SELECT refcount FROM blobs WHERE hash = ?`, sum[:]).Scan(&refcount); err != nil || refcount != 1 {
		t.Fatalf("refcount = %d err=%v", refcount, err)
	}
	// update title
	upd := &Op{Type: OpUpdateNode, Space: DefaultSpaceID, NodeID: n.ID, Actor: "bob@example.com", SetTitle: true, Title: "renamed", SetBookmark: true, Bookmark: &Bookmark{URL: "https://example.com/docs"}}
	if err := st.Do(ctx, upd); err != nil {
		t.Fatal(err)
	}
	if upd.ResultNode.Title != "renamed" || upd.ResultNode.Bookmark == nil || upd.ResultNode.Bookmark.URL != "https://example.com/docs" {
		t.Fatalf("update failed: %+v", upd.ResultNode)
	}
	if _, err := st.Node(DefaultSpaceID, n.ID); !err {
		t.Fatalf("image stale after update")
	}
	// invalid bookmark URL
	bad := &Op{Type: OpUpdateNode, Space: DefaultSpaceID, NodeID: n.ID, Actor: "bob@example.com", SetBookmark: true, Bookmark: &Bookmark{URL: "javascript:alert(1)"}}
	if err := st.Do(ctx, bad); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected validation error, got %v", err)
	}
	// clear content and bookmark
	clr := &Op{Type: OpUpdateNode, Space: DefaultSpaceID, NodeID: n.ID, Actor: "bob@example.com", SetContent: true, SetBookmark: true}
	if err := st.Do(ctx, clr); err != nil {
		t.Fatal(err)
	}
	if err := st.readerDB.QueryRow(`SELECT COUNT(*) FROM blobs`).Scan(&refcount); err != nil || refcount != 0 {
		t.Fatalf("expected blob removed, count=%d err=%v", refcount, err)
	}
	if clr.ResultNode.Content != (Sum{}) || clr.ResultNode.Bookmark != nil {
		t.Fatalf("clear failed: %+v", clr.ResultNode)
	}
}

func TestTrashRestorePurge(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	fs, _ := filestore.New(t.TempDir())
	sum, _, _ := fs.PutBytes([]byte("pdf"))
	a := mustCreate(t, st, ctx, &Op{Title: "A"})
	b := mustCreate(t, st, ctx, &Op{Parent: a.ID, Title: "B", Kind: KindPDF, Content: sum, ContentSize: 3, ContentMediaType: "application/pdf"})
	mustCreate(t, st, ctx, &Op{Parent: a.ID, Title: "C"})

	del := &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: a.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, del); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if del.ResultTrashID == uuid.Nil {
		t.Fatalf("missing trash id")
	}
	if _, ok := st.Node(DefaultSpaceID, b.ID); ok {
		t.Fatalf("subtree still in image")
	}
	// blob refcount stays reserved in trash
	var rc int
	if err := st.readerDB.QueryRow(`SELECT refcount FROM blobs WHERE hash = ?`, sum[:]).Scan(&rc); err != nil || rc != 1 {
		t.Fatalf("refcount in trash = %d err=%v", rc, err)
	}
	items, err := st.ListTrash(ctx, DefaultSpaceID)
	if err != nil || len(items) != 1 || items[0].SubtreeCount != 3 || items[0].RootTitle != "A" {
		t.Fatalf("trash list: %+v %v", items, err)
	}
	// restore to root
	rest := &Op{Type: OpRestoreTrash, Space: DefaultSpaceID, TrashID: del.ResultTrashID, Actor: "alice@example.com"}
	if err := st.Do(ctx, rest); err != nil {
		t.Fatalf("restore: %v", err)
	}
	img := st.Image(DefaultSpaceID)
	if len(img.Nodes) != 3 || img.Nodes[b.ID].Depth != 2 || img.Nodes[b.ID].Parent != a.ID {
		t.Fatalf("restore failed: %+v", img.Nodes)
	}
	if img.Nodes[b.ID].Content != sum {
		t.Fatalf("content lost")
	}
	// delete again and purge
	del2 := &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: a.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, del2); err != nil {
		t.Fatal(err)
	}
	purge := &Op{Type: OpPurgeTrash, Space: DefaultSpaceID, TrashID: del2.ResultTrashID, Actor: "alice@example.com"}
	if err := st.Do(ctx, purge); err != nil {
		t.Fatal(err)
	}
	if err := st.readerDB.QueryRow(`SELECT COUNT(*) FROM blobs`).Scan(&rc); err != nil || rc != 0 {
		t.Fatalf("purge did not release blob: %d %v", rc, err)
	}
	if items, _ := st.ListTrash(ctx, DefaultSpaceID); len(items) != 0 {
		t.Fatalf("trash not empty")
	}
	// purge missing
	if err := st.Do(ctx, &Op{Type: OpPurgeTrash, Space: DefaultSpaceID, TrashID: del2.ResultTrashID, Actor: "alice@example.com"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected not found, got %v", err)
	}
}

func TestBatchFailureIsolationAndPublishOrder(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	var mu sync.Mutex
	var events []Change
	st.SetPublisher(func(space uuid.UUID, changes []Change) {
		mu.Lock()
		events = append(events, changes...)
		mu.Unlock()
	})
	op1 := &Op{Type: OpCreateNode, Space: DefaultSpaceID, Actor: "alice@example.com", Title: "ok1"}
	op2 := &Op{Type: OpCreateNode, Space: DefaultSpaceID, Actor: "alice@example.com", Title: ""}
	op3 := &Op{Type: OpCreateNode, Space: DefaultSpaceID, Actor: "alice@example.com", Title: "ok2"}
	f1, f2, f3 := st.Enqueue(op1), st.Enqueue(op2), st.Enqueue(op3)
	if err := f2.Wait(ctx); !errors.Is(err, ErrValidation) {
		t.Fatalf("bad op error = %v", err)
	}
	if err := f1.Wait(ctx); err != nil {
		t.Fatalf("good op1 failed: %v", err)
	}
	if err := f3.Wait(ctx); err != nil {
		t.Fatalf("good op3 failed: %v", err)
	}
	if len(st.Image(DefaultSpaceID).Nodes) != 2 {
		t.Fatalf("expected 2 nodes")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 {
		t.Fatalf("expected 2 published events, got %d", len(events))
	}
	for _, ch := range events {
		if _, ok := st.Node(DefaultSpaceID, ch.Node.ID); !ok {
			t.Fatalf("event published before image swap")
		}
	}
}

func TestPauseBlocksWrites(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	resume, err := st.writer.Pause(ctx)
	if err != nil {
		t.Fatal(err)
	}
	op := &Op{Type: OpCreateNode, Space: DefaultSpaceID, Actor: "alice@example.com", Title: "blocked"}
	f := st.Enqueue(op)
	select {
	case <-time.After(80 * time.Millisecond):
	case <-func() chan struct{} {
		ch := make(chan struct{})
		go func() { _ = f.Wait(ctx); close(ch) }()
		return ch
	}():
		t.Fatalf("write completed while paused")
	}
	resume()
	if err := f.Wait(ctx); err != nil {
		t.Fatalf("write after resume: %v", err)
	}
}

func TestSpaceCreateAndRename(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	sp := &Op{Type: OpCreateSpace, Actor: "admin@example.com", Name: "Team"}
	if err := st.Do(ctx, sp); err != nil {
		t.Fatal(err)
	}
	if sp.ResultSpace == nil || sp.ResultSpace.Name != "Team" {
		t.Fatalf("space create failed")
	}
	rn := &Op{Type: OpRenameSpace, Space: sp.ResultSpace.ID, Actor: "admin@example.com", Name: "Team 2"}
	if err := st.Do(ctx, rn); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetSpace(ctx, sp.ResultSpace.ID)
	if err != nil || got.Name != "Team 2" {
		t.Fatalf("rename failed: %+v %v", got, err)
	}
}

func TestMaintenanceBackupRotateScrub(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	dir := t.TempDir()
	fs, err := filestore.New(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	sum, _, _ := fs.PutBytes([]byte("hello"))
	n := mustCreate(t, st, ctx, &Op{Title: "n", Content: sum, ContentSize: 5, ContentMediaType: "text/plain"})
	del := &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: n.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, del); err != nil {
		t.Fatal(err)
	}
	// orphan file in store
	_, _, _ = fs.PutBytes([]byte("orphan"))
	backupDir := filepath.Join(dir, "backup")
	now := time.Now().UTC().Add(time.Hour)
	cfg := MaintenanceConfig{BackupDir: backupDir, FileStore: fs, KeepSnapshots: 2, TrashTTL: time.Nanosecond, Now: func() time.Time { return now }}
	rep, err := st.RunMaintenance(ctx, cfg)
	if err != nil {
		t.Fatalf("maintenance: %v", err)
	}
	if rep.Snapshot == "" {
		t.Fatalf("no snapshot: %+v", rep.Steps)
	}
	if rep.DurationMS < 0 || rep.DurationMS > 60_000 {
		t.Fatalf("invalid maintenance duration: %d ms", rep.DurationMS)
	}
	info, err := os.Stat(rep.Snapshot)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("snapshot mode: %v %v", info, err)
	}
	if rep.TrashPurged != 1 {
		t.Fatalf("expected 1 purged node, got %d", rep.TrashPurged)
	}
	if rep.Scrub == nil || len(rep.Scrub.Orphan) < 1 {
		t.Fatalf("expected orphan report: %+v", rep.Scrub)
	}
	for _, sr := range rep.Steps {
		if !sr.OK {
			t.Fatalf("step failed: %+v", sr)
		}
	}
	// blob refcount decremented after expiry purge
	var count int
	if err := st.readerDB.QueryRow(`SELECT COUNT(*) FROM blobs`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expired trash blob not released: %d %v", count, err)
	}
	// rotate: run two more days with keep 2
	for day := 1; day <= 2; day++ {
		d := day
		cfg.Now = func() time.Time { return now.AddDate(0, 0, d) }
		if _, err := st.RunMaintenance(ctx, cfg); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(backupDir)
	snaps := 0
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".zst" {
			snaps++
		}
	}
	if snaps != 2 {
		t.Fatalf("expected 2 snapshots after rotation, got %d", snaps)
	}
	if st.LastMaintenance() == nil {
		t.Fatalf("last maintenance not recorded")
	}
	_ = backupDir
}

func TestPostCommitReloadFailureDoesNotReplay(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	if err := st.readerDB.Close(); err != nil {
		t.Fatal(err)
	}
	op := &Op{Type: OpCreateNode, Space: DefaultSpaceID, Actor: "alice@example.com", Title: "once"}
	if err := st.Do(ctx, op); err == nil {
		t.Fatal("expected reload failure")
	}
	var count int
	if err := st.writerDB.QueryRow(`SELECT COUNT(*) FROM nodes`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("committed op replayed after reload failure: count=%d", count)
	}
}

func TestIndexTextRoundtripAndMigrationSchema(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.db")
	old, err := sql.Open("sqlite", "file:"+filepath.ToSlash(oldPath))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(schemaSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`INSERT INTO meta(key, value) VALUES('schema_version', 1)`); err != nil {
		t.Fatal(err)
	}
	_ = old.Close()
	st, err := Open(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	text := strings.Repeat("Suchbegriff Schlüsselwort ", 5000)
	n := mustCreate(t, st, ctx, &Op{Title: "Index", Kind: KindPlain, IndexText: text})
	if !n.HasIndex {
		t.Fatal("index flag not set")
	}
	if got := st.IndexText(n); got != text {
		t.Fatalf("index text roundtrip mismatch: got %d bytes", len(got))
	}
	var flag int
	if err := st.readerDB.QueryRow(`SELECT has_index_text FROM nodes WHERE id = ?`, n.ID[:]).Scan(&flag); err != nil {
		t.Fatal(err)
	}
	if flag != 1 {
		t.Fatalf("has_index_text = %d", flag)
	}
	raw, err := st.idx.Read(n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 || len(raw) >= len(text)/10 {
		t.Fatalf("idx file not compressed: %d bytes", len(raw))
	}
	name := n.ID.String()
	wantPath := filepath.Join(dir, "idx", name[:2], name+".idx")
	if st.idx.Path(n.ID) != wantPath {
		t.Fatalf("idx path = %q want %q", st.idx.Path(n.ID), wantPath)
	}
	var ftsCount int
	if err := st.readerDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='node_fts'`).Scan(&ftsCount); err != nil || ftsCount != 1 {
		t.Fatalf("fts table missing: %d %v", ftsCount, err)
	}
	_ = st.Close()
	reopened, err := Open(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	rn, ok := reopened.Node(DefaultSpaceID, n.ID)
	if !ok || !rn.HasIndex || reopened.IndexText(rn) != text {
		t.Fatalf("index text not restored after reopen: ok=%v has=%v", ok, rn != nil && rn.HasIndex)
	}
	_ = reopened.Close()
	// fresh vs upgraded schema must match
	freshPath := filepath.Join(dir, "fresh.db")
	fresh, err := Open(freshPath)
	if err != nil {
		t.Fatal(err)
	}
	schemaOf := func(db *sql.DB) []string {
		rows, err := db.Query(`SELECT type || ':' || name || ':' || COALESCE(sql,'') FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' ORDER BY type, name`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		return out
	}
	upgraded2, err := Open(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded2.Close()
	defer fresh.Close()
	a := schemaOf(fresh.writerDB)
	b := schemaOf(upgraded2.writerDB)
	if len(a) != len(b) {
		t.Fatalf("schema mismatch: fresh=%v upgraded=%v", a, b)
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("schema mismatch at %d: %q != %q", i, a[i], b[i])
		}
	}
}

func TestIndexTextUpdateClearAndTrashRestore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	n := mustCreate(t, st, ctx, &Op{Title: "Index", Kind: KindPlain, IndexText: "alter begriff"})
	if n.HasIndex == false || st.IndexText(n) != "alter begriff" {
		t.Fatalf("initial index missing")
	}
	upd := &Op{Type: OpUpdateNode, Space: DefaultSpaceID, NodeID: n.ID, Actor: "alice@example.com",
		SetIndex: true, IndexText: "neuer begriff"}
	if err := st.Do(ctx, upd); err != nil {
		t.Fatal(err)
	}
	if got := st.IndexText(upd.ResultNode); got != "neuer begriff" {
		t.Fatalf("updated index = %q", got)
	}
	clear := &Op{Type: OpUpdateNode, Space: DefaultSpaceID, NodeID: n.ID, Actor: "alice@example.com",
		SetIndex: true, IndexText: ""}
	if err := st.Do(ctx, clear); err != nil {
		t.Fatal(err)
	}
	if clear.ResultNode.HasIndex || st.IndexText(clear.ResultNode) != "" || st.idx.Exists(n.ID) {
		t.Fatalf("index not cleared: has=%v exists=%v", clear.ResultNode.HasIndex, st.idx.Exists(n.ID))
	}
	rest := mustCreate(t, st, ctx, &Op{Title: "Keep", Kind: KindPlain, IndexText: "bleibt erhalten"})
	del := &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: rest.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, del); err != nil {
		t.Fatal(err)
	}
	if !st.idx.Exists(rest.ID) {
		t.Fatal("trash delete removed idx file")
	}
	res := &Op{Type: OpRestoreTrash, Space: DefaultSpaceID, TrashID: del.ResultTrashID, Actor: "alice@example.com"}
	if err := st.Do(ctx, res); err != nil {
		t.Fatal(err)
	}
	if got := st.IndexText(res.ResultNode); !res.ResultNode.HasIndex || got != "bleibt erhalten" {
		t.Fatalf("restored index = %q has=%v", got, res.ResultNode.HasIndex)
	}
}

func TestBookmarkURLTrimmedAndReadContentUTF8(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	bm := mustCreate(t, st, ctx, &Op{Title: "BM", Kind: KindBookmark, Bookmark: &Bookmark{URL: "  https://example.com/a  "}})
	if bm.Bookmark == nil || bm.Bookmark.URL != "https://example.com/a" {
		t.Fatalf("url not trimmed: %+v", bm.Bookmark)
	}
	text := strings.Repeat("äöüß ", 500)
	data, enc := CompressTextContent([]byte(text))
	if enc != "zstd" {
		t.Fatalf("expected zstd, got %q", enc)
	}
	fs, err := filestore.New(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	sum, size, err := fs.PutBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	n := mustCreate(t, st, ctx, &Op{Title: "MD", Kind: KindMarkdown, Content: sum, ContentSize: size, ContentMediaType: "text/markdown", ContentEncoding: enc})
	got, _, err := st.ReadContent(ctx, fs, n.Content, 5)
	if err != nil || !utf8.Valid(got) || len(got) == 0 {
		t.Fatalf("invalid utf8 truncation: %q err=%v", got, err)
	}
}
