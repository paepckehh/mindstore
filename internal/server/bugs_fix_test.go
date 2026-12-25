package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"paepcke.de/mindstore/internal/enrich"
	"paepcke.de/mindstore/internal/store"
)

func newFaviconSite(t *testing.T) *httptest.Server {
	t.Helper()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><head><title>Local</title><link rel="icon" href="/icon.svg" type="image/svg+xml"></head></html>`)
		case "/icon.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 8 8"><circle cx="4" cy="4" r="3"/></svg>`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(site.Close)
	return site
}

func newTestEnrich(t *testing.T, e *testEnv) *enrich.Service {
	t.Helper()
	svc := enrich.New(e.st, e.fs, slog.New(slog.NewTextHandler(io.Discard, nil)), true)
	return svc
}

// Snapshot requests for unknown spaces must not allocate per-space hubs
// (anonymous requests would otherwise leak goroutines and map entries).
func TestSnapshotUnknownSpaceDoesNotCreateHub(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	unknown := uuid.New()
	resp := doReq(t, "GET", e.httpS.URL+"/api/v1/s/"+unknown.String(), nil, nil, false, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown space snapshot = %d", resp.StatusCode)
	}
	if got := e.hubs.Count(); got != 0 {
		t.Fatalf("unknown snapshot created %d hub(s)", got)
	}
}

// P3-13: manual favicon fetch must be rate limited so rapid repeats cannot
// flood the SSE ring with near-identical node.upsert frames.
func TestFaviconFetchRateLimited(t *testing.T) {
	t.Parallel()
	site := newFaviconSite(t)
	e := newTestEnv(t, false)
	e.srv.enrich = newTestEnrich(t, e)
	e.startHTTP(t)
	c := e.cookie(t, "alice@example.com", false)
	base := e.httpS.URL + "/api/v1/s/" + store.DefaultSpaceID.String()

	bm := nodeMap(t, doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "B", "url": site.URL + "/"}, true, ""))
	id := bm["id"].(string)

	saw429 := false
	for i := 0; i < 8; i++ {
		resp := doReq(t, "POST", base+"/nodes/"+id+"/favicon/fetch", c, nil, true, "")
		if resp.StatusCode == http.StatusTooManyRequests {
			saw429 = true
			resp.Body.Close()
			break
		}
		resp.Body.Close()
	}
	if !saw429 {
		t.Fatal("favicon fetch never rate limited")
	}
}

// P0-1: after a commit the snapshot seq must let a subscriber replay every
// event newer than the served image (no permanently lost event N+1).
func TestSnapshotSeqAllowsEventReplay(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	c := e.cookie(t, "alice@example.com", false)
	base := e.httpS.URL + "/api/v1/s/" + store.DefaultSpaceID.String()

	created := nodeMap(t, doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "N1"}, true, ""))

	req, _ := http.NewRequest("GET", base, nil)
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	obj := readJSON(t, resp)
	seq := int(obj["seq"].(float64))
	if seq < 1 {
		t.Fatalf("snapshot seq too low: %d", seq)
	}

	// A late subscriber with since = 0 must be replayed the create event.
	resp, br, cancel := openSSE(t, base+"/events?since=0", nil)
	defer func() { cancel(); resp.Body.Close() }()
	deadline := time.After(3 * time.Second)
	for {
		var ev sseFrame
		done := make(chan struct{})
		go func() {
			ev = readSSE(t, br, 2*time.Second)
			close(done)
		}()
		select {
		case <-done:
		case <-deadline:
			t.Fatal("no node.upsert replayed for since=0")
		}
		if ev.Event == "node.upsert" {
			node, _ := ev.Data["data"].(map[string]any)
			if node["id"] != created["id"] {
				t.Fatalf("replayed wrong node: %v", node)
			}
			return
		}
	}
}
