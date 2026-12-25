package enrich

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"paepcke.de/mindstore/internal/filestore"
	"paepcke.de/mindstore/internal/store"
)

var png1x1 = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R', 0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0, 0x1f, 0x15, 0xc4, 0x89}

func TestFetchFaviconPrefersSVGAndParsesMeta(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><html><head><title> Test  Seite </title>
<meta name="description" content="Eine Beschreibung">
<meta name="keywords" content="alpha, beta">
<link rel="icon" href="/favicon.ico" type="image/x-icon">
<link rel="icon" href="/logo.svg" type="image/svg+xml" sizes="any">
</head><body></body></html>`)
	})
	mux.HandleFunc("/logo.svg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10"/></svg>`)
	})
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(png1x1) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	f := NewFetcher(true)
	fav, err := f.FetchFavicon(context.Background(), srv.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	if fav.Media != "image/svg+xml" || !strings.Contains(string(fav.Data), "<svg") {
		t.Fatalf("expected svg favicon, got %q %d bytes", fav.Media, len(fav.Data))
	}
	if fav.Page.Title != "Test Seite" || fav.Page.Description != "Eine Beschreibung" || fav.Page.Keywords != "alpha, beta" {
		t.Fatalf("page meta: %+v", fav.Page)
	}
	if _, err := ValidateFavicon([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), "image/svg+xml"); err == nil {
		t.Fatal("active svg accepted")
	}
	if _, err := ValidateFavicon([]byte("not an image"), "text/plain"); err == nil {
		t.Fatal("invalid favicon accepted")
	}
	// Private addresses are blocked by default.
	strict := NewFetcher(false)
	if _, err := strict.FetchFavicon(context.Background(), srv.URL+"/"); err == nil {
		t.Fatal("loopback fetch was not blocked")
	}
}

func TestEnrichBookmarkStoresFaviconAndIndex(t *testing.T) {
	t.Parallel()
	siteBase := ""
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<html><head><title>Werkstatt</title><meta name="description" content="Handbuch und Wiki"><link rel="icon" href="/i.png"></head></html>`)
	})
	mux.HandleFunc("/i.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png1x1)
	})
	mux.HandleFunc("/llms.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "# Werkstatt Index\nWichtige Begriffe fuer die Suche.")
	})
	mux.HandleFunc("/sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<urlset><url><loc>`+siteBase+`/docs</loc></url></urlset>`)
	})
	mux.HandleFunc("/docs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<html><head><title>Doku</title><meta name="keywords" content="anleitung"></head><body><h1>Erste Schritte</h1></body></html>`)
	})
	srv := httptest.NewServer(mux)
	siteBase = srv.URL
	defer srv.Close()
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
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	op := &store.Op{Type: store.OpCreateNode, Space: store.DefaultSpaceID, Actor: "alice@example.com",
		Title: "Site", Kind: store.KindBookmark, Bookmark: &store.Bookmark{URL: srv.URL + "/"}}
	if err := st.Do(ctx, op); err != nil {
		t.Fatal(err)
	}
	svc := New(st, fs, slog.New(slog.NewTextHandler(io.Discard, nil)), true)
	updated, err := svc.EnrichBookmark(ctx, store.DefaultSpaceID, op.ResultNode.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Bookmark.Favicon.IsZero() || !fs.Exists(updated.Bookmark.Favicon) {
		t.Fatal("favicon not stored")
	}
	if idx := st.IndexText(updated); !strings.Contains(idx, "Werkstatt") || !strings.Contains(idx, "Handbuch") || !strings.Contains(idx, "Wichtige Begriffe") || !strings.Contains(idx, "Erste Schritte") || !strings.Contains(idx, "anleitung") {
		t.Fatalf("missing site metadata in index: %q", idx)
	}
	if _, media, err := st.BlobMeta(ctx, updated.Bookmark.Favicon); err != nil || media != "image/png" {
		t.Fatalf("favicon media=%q err=%v", media, err)
	}
}

func TestFetchFaviconFollowsRedirectBaseURL(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/sub/", http.StatusFound)
	})
	mux.HandleFunc("/sub/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<html><head><title>Sub</title><link rel="icon" href="icon.png" type="image/png"></head></html>`)
	})
	mux.HandleFunc("/sub/icon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png1x1)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	fav, err := NewFetcher(true).FetchFavicon(context.Background(), srv.URL+"/start")
	if err != nil {
		t.Fatal(err)
	}
	if fav.Media != "image/png" || fav.Page.Title != "Sub" {
		t.Fatalf("redirect favicon: %+v", fav)
	}
}
