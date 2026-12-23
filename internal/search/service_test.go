package search

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"paepcke.de/mindstore/internal/filestore"
	"paepcke.de/mindstore/internal/store"
)

func TestRebuildIndexesAllFieldsAndUpdates(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	fs, err := filestore.New(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sum, size, _ := fs.PutBytes([]byte("# Handbuch\nSuchbarer Inhalt"))
	create := &store.Op{
		Type: store.OpCreateNode, Space: store.DefaultSpaceID, NodeID: uuid.New(),
		Actor: "alice@example.com", Title: "Titel", Subtitle: "Untertitel",
		Kind: store.KindMarkdown, Content: sum, ContentSize: size,
		ContentMediaType: "text/markdown; charset=utf-8",
		IndexText:        "Schlüsselwort Zusatz",
	}
	if err := st.Do(ctx, create); err != nil {
		t.Fatal(err)
	}
	svc := New(st, fs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"Titel", "Untertit", "Handbuch", "Inhalt", "Schlüssel"} {
		hits, err := st.SearchFTS(ctx, store.DefaultSpaceID, store.BuildFTSQuery(q), store.SearchFilter{}, 20)
		if err != nil {
			t.Fatalf("query %q: %v", q, err)
		}
		if len(hits) != 1 || hits[0].NodeID != create.NodeID {
			t.Fatalf("query %q hits=%+v", q, hits)
		}
	}
	// update title and verify async listener update
	upd := &store.Op{Type: store.OpUpdateNode, Space: store.DefaultSpaceID, NodeID: create.NodeID,
		Actor: "alice@example.com", SetTitle: true, Title: "Neuer Titel", SetIndex: true, IndexText: "Frischer Begriff"}
	if err := st.Do(ctx, upd); err != nil {
		t.Fatal(err)
	}
	if err := svc.WaitIdle(ctx, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	hits, err := st.SearchFTS(ctx, store.DefaultSpaceID, store.BuildFTSQuery("frischer"), store.SearchFilter{}, 20)
	if err != nil || len(hits) != 1 {
		t.Fatalf("updated index: %+v %v", hits, err)
	}
	if hits[0].Index == "" || !strings.Contains(hits[0].Index, "Frischer") {
		t.Fatalf("missing index snippet: %+v", hits[0])
	}
	// delete removes row
	if err := st.Do(ctx, &store.Op{Type: store.OpDeleteNode, Space: store.DefaultSpaceID, NodeID: create.NodeID, Actor: "alice@example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.WaitIdle(ctx, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	hits, err = st.SearchFTS(ctx, store.DefaultSpaceID, store.BuildFTSQuery("Titel"), store.SearchFilter{}, 20)
	if err != nil || len(hits) != 0 {
		t.Fatalf("deleted node still indexed: %+v %v", hits, err)
	}
}

func TestBuildFTSQueryEscapes(t *testing.T) {
	t.Parallel()
	got := store.BuildFTSQuery(`  Hello, "Wörld" OR foo*  `)
	want := `"hello"* AND "wörld"* AND "or"* AND "foo"*`
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestDeleteSubtreeRemovesAllFTSRows(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	fs, err := filestore.New(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	parent := &store.Op{Type: store.OpCreateNode, Space: store.DefaultSpaceID, Actor: "alice@example.com", Title: "ElternEltern"}
	if err := st.Do(ctx, parent); err != nil {
		t.Fatal(err)
	}
	child := &store.Op{Type: store.OpCreateNode, Space: store.DefaultSpaceID, Parent: parent.ResultNode.ID, Actor: "alice@example.com", Title: "KindKind"}
	if err := st.Do(ctx, child); err != nil {
		t.Fatal(err)
	}
	svc := New(st, fs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := st.FTSRowCount(ctx); err != nil || n != 2 {
		t.Fatalf("fts rows=%d err=%v", n, err)
	}
	if err := st.Do(ctx, &store.Op{Type: store.OpDeleteNode, Space: store.DefaultSpaceID, NodeID: parent.ResultNode.ID, Actor: "alice@example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.WaitIdle(ctx, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if n, err := st.FTSRowCount(ctx); err != nil || n != 0 {
		t.Fatalf("stale fts rows after subtree delete: %d err=%v", n, err)
	}
}

func TestBookmarkURLSearchableWithoutEnrichment(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	fs, err := filestore.New(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	op := &store.Op{Type: store.OpCreateNode, Space: store.DefaultSpaceID, Actor: "alice@example.com",
		Title: "Link", Kind: store.KindBookmark, Bookmark: &store.Bookmark{URL: "https://example.org/uniqueurlwort/path"}}
	if err := st.Do(ctx, op); err != nil {
		t.Fatal(err)
	}
	svc := New(st, fs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	hits, err := st.SearchFTS(ctx, store.DefaultSpaceID, store.BuildFTSQuery("uniqueurlwort"), store.SearchFilter{}, 20)
	if err != nil || len(hits) != 1 {
		t.Fatalf("bookmark url not indexed: %+v err=%v", hits, err)
	}
}
