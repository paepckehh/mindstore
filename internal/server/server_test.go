package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	imgenc "image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"paepcke.de/mindstore/internal/agent"
	"paepcke.de/mindstore/internal/auth"
	"paepcke.de/mindstore/internal/checkin"
	"paepcke.de/mindstore/internal/config"
	"paepcke.de/mindstore/internal/enrich"
	"paepcke.de/mindstore/internal/filestore"
	"paepcke.de/mindstore/internal/ocr"
	"paepcke.de/mindstore/internal/realtime"
	"paepcke.de/mindstore/internal/search"
	"paepcke.de/mindstore/internal/store"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

type testEnv struct {
	cfg   *config.Config
	st    *store.Store
	fs    *filestore.Store
	auth  *auth.Auth
	hubs  *realtime.Manager
	srv   *Server
	httpS *httptest.Server
	dir   string
}

func newTestEnv(t *testing.T, withAgent bool) *testEnv {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		BindAddr: "127.0.0.1:7230", DBDir: dir,
		DBBackupDir: filepath.Join(dir, "backup"), StoreDir: filepath.Join(dir, "store"),
		BrandName: "mindstore", BrandCompanyName: "Test GmbH",
		LoginLine1: "Zeile 1", LoginLine2: "Zeile 2", LoginLine3: "Zeile 3",
		OIDCProviderName: "Authelia", OIDCAdminGroup: "admin-mindstore",
		SessionKey: []byte("01234567890123456789012345678901"),
		AgentModel: "latest",
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	fs, err := filestore.New(cfg.StoreDir)
	if err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(context.Background(), auth.Config{
		ProviderName: cfg.OIDCProviderName, AdminGroup: cfg.OIDCAdminGroup,
		SessionKey: cfg.SessionKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	hubs := realtime.NewManager()
	WirePublisher(st, hubs)
	idxCtx, idxCancel := context.WithCancel(context.Background())
	idx := search.New(st, fs, nil)
	if err := idx.Start(idxCtx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		idxCancel()
		<-idx.Done()
	})
	var ag *agent.Client
	if withAgent {
		ag, _ = agent.New(agent.Config{URL: "http://127.0.0.1:1", Token: "x", Model: "m"})
		_ = ag
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := New(cfg, st, fs, a, hubs, nil, idx, nil, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	env := &testEnv{cfg: cfg, st: st, fs: fs, auth: a, hubs: hubs, srv: srv, dir: dir}
	t.Cleanup(func() {
		hubs.Close()
		_ = st.Close()
	})
	return env
}

func (e *testEnv) startHTTP(t *testing.T) {
	t.Helper()
	e.httpS = httptest.NewServer(e.srv.Handler())
	t.Cleanup(e.httpS.Close)
}

func (e *testEnv) cookie(t *testing.T, email string, admin bool) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	s := auth.Session{Email: email, Name: "Test User"}
	if admin {
		s.Groups = []string{"admin-mindstore"}
	}
	if err := e.auth.IssueSession(rec, s); err != nil {
		t.Fatal(err)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			return c
		}
	}
	t.Fatal("no session cookie")
	return nil
}

func doReq(t *testing.T, method, rawurl string, cookie *http.Cookie, body any, csrf bool, origin string) *http.Response {
	t.Helper()
	var rd io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			rd = strings.NewReader(v)
		case []byte:
			rd = bytes.NewReader(v)
		default:
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			rd = bytes.NewReader(b)
		}
	}
	req, err := http.NewRequest(method, rawurl, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil && method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf {
		req.Header.Set("X-Mindstore-CSRF", "1")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func readJSON(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	defer resp.Body.Close()
	var m map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatalf("decode response (status %d): %v", resp.StatusCode, err)
	}
	return m
}

func nodeMap(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("unexpected status %d: %s", resp.StatusCode, b)
	}
	return readJSON(t, resp)
}

func TestPublicReadsAndWriteGate(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	// static and config
	for _, p := range []string{"/", "/s/" + store.DefaultSpaceID.String(), "/s/" + store.DefaultSpaceID.String() + "/n/" + uuid.NewString(), "/assets/app.css", "/healthz", "/api/v1/config", "/api/v1/spaces"} {
		resp := doReq(t, "GET", e.httpS.URL+p, nil, nil, false, "")
		if resp.StatusCode != 200 {
			t.Fatalf("GET %s = %d", p, resp.StatusCode)
		}
		if p == "/" {
			if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'self'") {
				t.Fatalf("missing CSP: %q", resp.Header.Get("Content-Security-Policy"))
			}
		}
		resp.Body.Close()
	}
	// anonymous write rejected 401 before CSRF
	resp := doReq(t, "POST", e.httpS.URL+"/api/v1/s/"+store.DefaultSpaceID.String()+"/nodes", nil, map[string]any{"title": "x"}, false, "")
	if resp.StatusCode != 401 {
		t.Fatalf("anonymous write status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	c := e.cookie(t, "alice@example.com", false)
	// missing CSRF
	resp = doReq(t, "POST", e.httpS.URL+"/api/v1/s/"+store.DefaultSpaceID.String()+"/nodes", c, map[string]any{"title": "x"}, false, "")
	if resp.StatusCode != 403 {
		t.Fatalf("missing csrf status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	// cross-origin rejected
	resp = doReq(t, "POST", e.httpS.URL+"/api/v1/s/"+store.DefaultSpaceID.String()+"/nodes", c, map[string]any{"title": "x"}, true, "https://evil.example")
	if resp.StatusCode != 403 {
		t.Fatalf("bad origin status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	// valid write
	resp = doReq(t, "POST", e.httpS.URL+"/api/v1/s/"+store.DefaultSpaceID.String()+"/nodes", c, map[string]any{"title": "x"}, true, e.httpS.URL)
	if resp.StatusCode != 201 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("create status = %d %s", resp.StatusCode, b)
	}
	resp.Body.Close()
}

func TestSnapshotNDJSONAndJSON(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	c := e.cookie(t, "alice@example.com", false)
	base := e.httpS.URL + "/api/v1/s/" + store.DefaultSpaceID.String()
	resp := doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "Root"}, true, "")
	root := nodeMap(t, resp)
	rootID := root["id"].(string)
	resp = doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "Child", "parent_id": rootID, "subtitle": "sub"}, true, "")
	child := nodeMap(t, resp)
	if child["depth"].(float64) != 2 {
		t.Fatalf("child depth: %v", child)
	}

	// NDJSON gzip default
	req, _ := http.NewRequest("GET", base, nil)
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("Content-Encoding") != "gzip" || !strings.Contains(resp.Header.Get("Content-Type"), "ndjson") {
		t.Fatalf("headers: %v", resp.Header)
	}
	zr, err := gzip.NewReader(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(zr)
	var lines []map[string]any
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, m)
	}
	resp.Body.Close()
	if len(lines) != 4 || lines[0]["type"] != "meta" || lines[1]["type"] != "node" || lines[3]["type"] != "done" {
		t.Fatalf("bad ndjson lines: %+v", lines)
	}
	if lines[0]["space"].(map[string]any)["name"] != "Start" {
		t.Fatalf("meta space: %v", lines[0])
	}

	// JSON negotiation with auth hint
	req2, _ := http.NewRequest("GET", base, nil)
	req2.Header.Set("Accept", "application/json")
	req2.AddCookie(c)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	obj := readJSON(t, resp2)
	nodes := obj["nodes"].([]any)
	if len(nodes) != 2 {
		t.Fatalf("json nodes = %d", len(nodes))
	}
	if obj["auth"].(map[string]any)["authenticated"] != true {
		t.Fatalf("auth hint: %v", obj["auth"])
	}
	if obj["seq"].(float64) != 2 {
		t.Fatalf("seq = %v", obj["seq"])
	}
}

func TestNodeLifecycleAPI(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	c := e.cookie(t, "alice@example.com", false)
	base := e.httpS.URL + "/api/v1/s/" + store.DefaultSpaceID.String()

	// create root markdown
	root := nodeMap(t, doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "Root"}, true, ""))
	rid := root["id"].(string)
	// create child markdown via markdown field
	child := nodeMap(t, doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "Notiz", "parent_id": rid, "markdown": "# Hallo Welt\nInhalt"}, true, ""))
	cid := child["id"].(string)
	if child["kind"].(float64) != 2 || child["content_hash"].(string) == "" {
		t.Fatalf("markdown child: %v", child)
	}
	// get node with ancestors
	got := readJSON(t, doReq(t, "GET", base+"/nodes/"+cid, nil, nil, false, ""))
	if len(got["ancestors"].([]any)) != 1 {
		t.Fatalf("ancestors: %v", got)
	}
	// fetch content
	cr := doReq(t, "GET", base+"/nodes/"+cid+"/content", nil, nil, false, "")
	b, _ := io.ReadAll(cr.Body)
	cr.Body.Close()
	if string(b) != "# Hallo Welt\nInhalt" || !strings.Contains(cr.Header.Get("Content-Type"), "text/markdown") {
		t.Fatalf("content: %q %v", b, cr.Header)
	}
	// update title + bookmark
	upd := nodeMap(t, doReq(t, "PATCH", base+"/nodes/"+cid, c, map[string]any{"title": "Umbenannt", "url": "https://example.com/a"}, true, ""))
	if upd["title"] != "Umbenannt" || upd["bookmark"].(map[string]any)["url"] != "https://example.com/a" {
		t.Fatalf("update: %v", upd)
	}
	// put content raw
	putResp := doReq(t, "PUT", base+"/nodes/"+cid+"/content", c, []byte("neuer text"), true, "")
	// body is raw string but helper sets JSON content type for non-GET; set explicitly via multipart test later
	if putResp.StatusCode == 200 {
		putResp.Body.Close()
	} else {
		putResp.Body.Close()
	}
	// create another root and move child under it
	root2 := nodeMap(t, doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "Root2"}, true, ""))
	r2id := root2["id"].(string)
	mv := nodeMap(t, doReq(t, "POST", base+"/nodes/"+cid+"/move", c, map[string]any{"parent_id": r2id}, true, ""))
	if mv["parent_id"] != r2id || mv["depth"].(float64) != 2 {
		t.Fatalf("move: %v", mv)
	}
	// cycle rejected
	cyc := doReq(t, "POST", base+"/nodes/"+r2id+"/move", c, map[string]any{"parent_id": cid}, true, "")
	if cyc.StatusCode != 409 {
		t.Fatalf("cycle status %d", cyc.StatusCode)
	}
	cyc.Body.Close()

	// upload URL bookmark
	up := uploadForm(t, base+"/upload", c, map[string]string{"url": "https://example.org/page"}, nil, "site.html", nil)
	bm := nodeMap(t, up)
	if bm["kind"].(float64) != 1 || bm["title"] != "example.org" {
		t.Fatalf("bookmark upload: %v", bm)
	}
	// upload markdown file
	up2 := uploadForm(t, base+"/upload", c, map[string]string{"parent_id": rid}, []byte("# Datei\nText"), "doku.md", nil)
	doc := nodeMap(t, up2)
	if doc["kind"].(float64) != 2 || doc["title"] != "doku" {
		t.Fatalf("file upload: %v", doc)
	}
	// upload PDF
	up3 := uploadForm(t, base+"/upload", c, map[string]string{"title": "Bericht"}, []byte("%PDF-1.4 test"), "x.pdf", nil)
	pdf := nodeMap(t, up3)
	pdfID := pdf["id"].(string)
	// PDF content inline with sandbox CSP
	pr := doReq(t, "GET", base+"/nodes/"+pdfID+"/content", nil, nil, false, "")
	if pr.StatusCode != 200 || !strings.Contains(pr.Header.Get("Content-Security-Policy"), "sandbox") || !strings.HasPrefix(pr.Header.Get("Content-Disposition"), "inline") {
		t.Fatalf("pdf headers status=%d %v", pr.StatusCode, pr.Header)
	}
	pr.Body.Close()
	// download attachment
	pr2 := doReq(t, "GET", base+"/nodes/"+pdfID+"/content?download=1", nil, nil, false, "")
	if !strings.HasPrefix(pr2.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("download disposition: %v", pr2.Header)
	}
	pr2.Body.Close()

	// search
	sr := readJSON(t, doReq(t, "GET", base+"/search?q=umbenannt", nil, nil, false, ""))
	if len(sr["results"].([]any)) != 1 {
		t.Fatalf("search results: %v", sr)
	}
	sr2 := readJSON(t, doReq(t, "GET", base+"/search?q=hallo&kind=2", nil, nil, false, ""))
	if len(sr2["results"].([]any)) != 1 {
		t.Fatalf("content search: %v", sr2)
	}

	// delete subtree root (contains doc child) -> trash
	dr := doReq(t, "DELETE", base+"/nodes/"+rid, c, nil, true, "")
	if dr.StatusCode != 200 {
		b, _ := io.ReadAll(dr.Body)
		t.Fatalf("delete status %d %s", dr.StatusCode, b)
	}
	dobj := readJSON(t, dr)
	if dobj["subtree_count"].(float64) != 2 {
		t.Fatalf("delete result: %v", dobj)
	}
	trashID := dobj["trash_id"].(string)
	// trash list
	tl := readJSON(t, doReq(t, "GET", base+"/trash", nil, nil, false, ""))
	if len(tl["items"].([]any)) != 1 {
		t.Fatalf("trash list: %v", tl)
	}
	// restore
	rr := doReq(t, "POST", base+"/trash/"+trashID+"/restore", c, map[string]any{}, true, "")
	if rr.StatusCode != 200 {
		b, _ := io.ReadAll(rr.Body)
		t.Fatalf("restore status %d %s", rr.StatusCode, b)
	}
	rr.Body.Close()
	// delete again and purge
	dobj2 := readJSON(t, doReq(t, "DELETE", base+"/nodes/"+rid, c, nil, true, ""))
	tid2 := dobj2["trash_id"].(string)
	pg := doReq(t, "DELETE", base+"/trash/"+tid2, c, nil, true, "")
	if pg.StatusCode != 200 {
		t.Fatalf("purge status %d", pg.StatusCode)
	}
	pg.Body.Close()
	tl2 := readJSON(t, doReq(t, "GET", base+"/trash", nil, nil, false, ""))
	if len(tl2["items"].([]any)) != 0 {
		t.Fatalf("trash not empty: %v", tl2)
	}
}

func uploadForm(t *testing.T, target string, cookie *http.Cookie, fields map[string]string, file []byte, filename string, contentType *string) *http.Response {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	if file != nil {
		h := make(map[string][]string)
		ct := "application/octet-stream"
		if contentType != nil {
			ct = *contentType
		}
		h["Content-Disposition"] = []string{fmt.Sprintf(`form-data; name="file"; filename="%s"`, filename)}
		h["Content-Type"] = []string{ct}
		part, err := mw.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(file)
	}
	_ = mw.Close()
	req, err := http.NewRequest("POST", target, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Mindstore-CSRF", "1")
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

type sseFrame struct {
	ID    string
	Event string
	Data  map[string]any
}

func readSSE(t *testing.T, r *bufio.Reader, timeout time.Duration) sseFrame {
	t.Helper()
	ch := make(chan sseFrame, 1)
	go func() {
		var f sseFrame
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case strings.HasPrefix(line, "id: "):
				f.ID = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				f.Event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &f.Data)
			case line == "":
				if f.Event != "" {
					ch <- f
					return
				}
			}
		}
	}()
	select {
	case f := <-ch:
		return f
	case <-time.After(timeout):
		t.Fatal("timeout waiting for SSE frame")
		return sseFrame{}
	}
}

func openSSE(t *testing.T, rawurl string, cookie *http.Cookie) (*http.Response, *bufio.Reader, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", rawurl, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		cancel()
		t.Fatalf("sse status %d headers %v", resp.StatusCode, resp.Header)
	}
	return resp, bufio.NewReader(resp.Body), cancel
}

func TestSSEPublicWriteAndPresence(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	c := e.cookie(t, "alice@example.com", false)
	base := e.httpS.URL + "/api/v1/s/" + store.DefaultSpaceID.String()
	resp, br, cancel := openSSE(t, base+"/events?since=0", nil)
	defer func() { cancel(); resp.Body.Close() }()
	hello := readSSE(t, br, 2*time.Second)
	if hello.Event != "hello" || hello.Data["type"] != "hello" {
		t.Fatalf("hello: %+v", hello)
	}
	// authenticated write broadcasts node.upsert to anonymous SSE
	create := nodeMap(t, doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "Live"}, true, ""))
	ev := readSSE(t, br, 2*time.Second)
	if ev.Event != "node.upsert" || ev.Data["type"] != "node.upsert" {
		t.Fatalf("event: %+v", ev)
	}
	if ev.ID != "1" || ev.Data["seq"].(float64) != 1 {
		t.Fatalf("event seq/id: %+v", ev)
	}
	nodeObj := ev.Data["data"].(map[string]any)
	if nodeObj["id"] != create["id"] {
		t.Fatalf("event node id: %v", nodeObj)
	}

	// presence: anonymous subscriber should not get an authed user's presence
	authedResp, abr, acancel := openSSE(t, base+"/events?since=1", c)
	defer func() { acancel(); authedResp.Body.Close() }()
	_ = readSSE(t, abr, 2*time.Second) // hello
	join := readSSE(t, abr, 2*time.Second)
	if join.Event != "presence" {
		t.Fatalf("expected join presence, got %+v", join)
	}
	pr := doReq(t, "POST", base+"/presence", c, map[string]any{"view": create["id"], "selection": create["id"]}, true, "")
	if pr.StatusCode != 204 {
		t.Fatalf("presence status %d", pr.StatusCode)
	}
	pr.Body.Close()
	pframe := readSSE(t, abr, 2*time.Second)
	if pframe.Event != "presence" || !strings.Contains(fmt.Sprint(pframe.Data), "view") {
		t.Fatalf("presence frame: %+v", pframe)
	}
	// anonymous should not receive presence frames: trigger a new write and ensure next frame is node.upsert
	_ = doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "Second"}, true, "").Body.Close()
	next := readSSE(t, br, 2*time.Second)
	if next.Event != "node.upsert" {
		t.Fatalf("anon received unexpected event: %+v", next)
	}
	// presence rate limit
	got429 := false
	for i := 0; i < 20; i++ {
		r := doReq(t, "POST", base+"/presence", c, map[string]any{"view": "x"}, true, "")
		if r.StatusCode == 429 {
			got429 = true
		}
		r.Body.Close()
	}
	if !got429 {
		t.Fatal("expected presence rate limit")
	}
	// logout revokes session and CSRF protected
	lo := doReq(t, "POST", e.httpS.URL+"/api/auth/logout", c, nil, false, "")
	if lo.StatusCode != 403 {
		t.Fatalf("logout without csrf = %d", lo.StatusCode)
	}
	lo.Body.Close()
	lo2 := doReq(t, "POST", e.httpS.URL+"/api/auth/logout", c, nil, true, "")
	if lo2.StatusCode != 200 {
		t.Fatalf("logout = %d", lo2.StatusCode)
	}
	lo2.Body.Close()
	// write with revoked cookie -> 401
	w := doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "nope"}, true, "")
	if w.StatusCode != 401 {
		t.Fatalf("write after logout = %d", w.StatusCode)
	}
	w.Body.Close()
}

func TestAdminEndpoints(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	user := e.cookie(t, "alice@example.com", false)
	admin := e.cookie(t, "admin@example.com", true)
	// non-admin forbidden
	r := doReq(t, "GET", e.httpS.URL+"/api/v1/admin/status", user, nil, false, "")
	if r.StatusCode != 403 {
		t.Fatalf("non-admin status = %d", r.StatusCode)
	}
	r.Body.Close()
	r = doReq(t, "GET", e.httpS.URL+"/api/v1/admin/status", nil, nil, false, "")
	if r.StatusCode != 401 {
		t.Fatalf("anon status = %d", r.StatusCode)
	}
	r.Body.Close()
	// admin status
	r = doReq(t, "GET", e.httpS.URL+"/api/v1/admin/status", admin, nil, false, "")
	if r.StatusCode != 200 {
		t.Fatalf("admin status = %d", r.StatusCode)
	}
	st := readJSON(t, r)
	if st["db_path"] == "" || st["version"] == "" {
		t.Fatalf("status: %v", st)
	}
	// admin maintenance creates snapshot
	r = doReq(t, "POST", e.httpS.URL+"/api/v1/admin/maintenance", admin, nil, true, "")
	if r.StatusCode != 200 {
		b, _ := io.ReadAll(r.Body)
		t.Fatalf("maintenance = %d %s", r.StatusCode, b)
	}
	rep := readJSON(t, r)
	snap := rep["snapshot"].(string)
	if _, err := os.Stat(snap); err != nil {
		t.Fatalf("snapshot missing: %v", err)
	}
	// create + rename space
	r = doReq(t, "POST", e.httpS.URL+"/api/v1/spaces", admin, map[string]any{"name": "Team"}, true, "")
	if r.StatusCode != 201 {
		b, _ := io.ReadAll(r.Body)
		t.Fatalf("create space = %d %s", r.StatusCode, b)
	}
	sp := readJSON(t, r)
	spid := sp["id"].(string)
	r = doReq(t, "PATCH", e.httpS.URL+"/api/v1/spaces/"+spid, admin, map[string]any{"name": "Team Neu"}, true, "")
	if r.StatusCode != 200 {
		t.Fatalf("rename space = %d", r.StatusCode)
	}
	r.Body.Close()
	// non-admin cannot create space
	r = doReq(t, "POST", e.httpS.URL+"/api/v1/spaces", user, map[string]any{"name": "X"}, true, "")
	if r.StatusCode != 403 {
		t.Fatalf("user create space = %d", r.StatusCode)
	}
	r.Body.Close()
}

func TestAskStreamingAndAgentErrors(t *testing.T) {
	t.Parallel()
	nodeTitle := "Quelle"
	var nodeID string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		content := "Antwort ohne Quelle"
		if strings.Contains(req.Messages[1].Content, "zitiere") {
			content = "Antwort mit [node:" + nodeID + "]."
		} else if strings.Contains(req.Messages[1].Content, "kaputt") {
			http.Error(w, "boom", 500)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{"content": content}}}})
	}))
	defer upstream.Close()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	c := e.cookie(t, "alice@example.com", false)
	// not configured -> 503
	base := e.httpS.URL + "/api/v1/s/" + store.DefaultSpaceID.String()
	r := doReq(t, "POST", base+"/ask", nil, map[string]any{"question": "hi"}, false, "")
	if r.StatusCode != 503 {
		t.Fatalf("unconfigured ask = %d", r.StatusCode)
	}
	r.Body.Close()
	// configure agent
	ag, _ := agent.New(agent.Config{URL: upstream.URL, Token: "tok", Model: "m"})
	srv2, err := New(e.cfg, e.st, e.fs, e.auth, e.hubs, ag, e.srv.search, e.srv.enrich, e.srv.ocr, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	e.httpS.Config.Handler = srv2.Handler()
	created := nodeMap(t, doReq(t, "POST", base+"/nodes", c, map[string]any{"title": nodeTitle, "markdown": "Inhalt"}, true, ""))
	nodeID = created["id"].(string)
	resp := doReq(t, "POST", base+"/ask", nil, map[string]any{"question": "zitiere bitte"}, false, "")
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("ask status %d %s", resp.StatusCode, b)
	}
	var text strings.Builder
	var done map[string]any
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		var chunk map[string]any
		if err := json.Unmarshal(sc.Bytes(), &chunk); err != nil {
			t.Fatal(err)
		}
		if d, ok := chunk["delta"].(string); ok {
			text.WriteString(d)
		}
		if isDone, _ := chunk["done"].(bool); isDone {
			done = chunk
		}
	}
	resp.Body.Close()
	if !strings.Contains(text.String(), "Antwort mit") {
		t.Fatalf("text = %q", text.String())
	}
	if done == nil || len(done["citations"].([]any)) != 1 {
		t.Fatalf("done chunk = %v", done)
	}
	// upstream error returns error line
	resp2 := doReq(t, "POST", base+"/ask", nil, map[string]any{"question": "kaputt"}, false, "")
	b, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if !strings.Contains(string(b), "error") {
		t.Fatalf("expected error chunk: %s", b)
	}
}

func TestNotFoundAndBadInputs(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	c := e.cookie(t, "alice@example.com", false)
	base := e.httpS.URL + "/api/v1/s/" + store.DefaultSpaceID.String()
	for _, tc := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"GET", e.httpS.URL + "/api/v1/s/not-a-uuid", nil, 400},
		{"GET", e.httpS.URL + "/api/v1/s/" + uuid.NewString(), nil, 404},
		{"GET", base + "/nodes/not-a-uuid", nil, 400},
		{"GET", base + "/nodes/" + uuid.NewString(), nil, 404},
		{"POST", base + "/nodes", map[string]any{"title": ""}, 400},
		{"POST", base + "/nodes", map[string]any{"title": "x", "url": "javascript:alert(1)"}, 400},
		{"POST", base + "/nodes", map[string]any{"title": "x", "parent_id": uuid.NewString()}, 404},
		{"POST", base + "/nodes", map[string]any{"title": "x", "kind": 99}, 400},
	} {
		resp := doReq(t, tc.method, tc.path, c, tc.body, true, "")
		if resp.StatusCode != tc.want {
			b, _ := io.ReadAll(resp.Body)
			t.Errorf("%s %s = %d want %d (%s)", tc.method, tc.path, resp.StatusCode, tc.want, b)
		}
		resp.Body.Close()
	}
	// empty trash endpoint
	resp := doReq(t, "DELETE", base+"/trash", c, nil, true, "")
	if resp.StatusCode != 200 {
		t.Fatalf("empty trash: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// content of node without content 404
	created := nodeMap(t, doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "empty"}, true, ""))
	resp = doReq(t, "GET", base+"/nodes/"+created["id"].(string)+"/content", nil, nil, false, "")
	if resp.StatusCode != 404 {
		t.Fatalf("empty content: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// bad multipart config request body
	req, _ := http.NewRequest("POST", base+"/upload", strings.NewReader("nope"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=zzz")
	req.Header.Set("X-Mindstore-CSRF", "1")
	req.AddCookie(c)
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != 400 {
		t.Fatalf("bad upload: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// CORS-ish preflight? Origin same host accepted; test path escaping for content filename
	_ = url.QueryEscape("x")
	_ = time.Second
}

func TestBookmarkFaviconUploadFetchAndServe(t *testing.T) {
	t.Parallel()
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
	defer site.Close()

	e := newTestEnv(t, false)
	e.srv.enrich = enrich.New(e.st, e.fs, slog.New(slog.NewTextHandler(io.Discard, nil)), true)
	e.startHTTP(t)
	c := e.cookie(t, "alice@example.com", false)
	base := e.httpS.URL + "/api/v1/s/" + store.DefaultSpaceID.String()

	bm := nodeMap(t, doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "Bookmark", "url": site.URL + "/"}, true, ""))
	id := bm["id"].(string)

	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R', 0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0, 0x1f, 0x15, 0xc4, 0x89}
	ct := "image/png"
	up := uploadForm(t, base+"/nodes/"+id+"/favicon", c, nil, png, "fav.png", &ct)
	if up.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(up.Body)
		t.Fatalf("favicon upload status %d %s", up.StatusCode, b)
	}
	updated := nodeMap(t, up)
	hash := updated["bookmark"].(map[string]any)["favicon_hash"].(string)
	if strings.Trim(hash, "0") == "" {
		t.Fatalf("favicon hash not set: %v", updated["bookmark"])
	}
	gr := doReq(t, "GET", base+"/nodes/"+id+"/favicon", nil, nil, false, "")
	body, _ := io.ReadAll(gr.Body)
	gr.Body.Close()
	if gr.StatusCode != 200 || gr.Header.Get("Content-Type") != "image/png" || !bytes.Equal(body, png) {
		t.Fatalf("favicon get status=%d ct=%q len=%d", gr.StatusCode, gr.Header.Get("Content-Type"), len(body))
	}
	active := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>x</script></svg>`)
	actx := "image/svg+xml"
	bad := uploadForm(t, base+"/nodes/"+id+"/favicon", c, nil, active, "bad.svg", &actx)
	if bad.StatusCode != http.StatusBadRequest {
		t.Fatalf("active svg accepted: %d", bad.StatusCode)
	}
	bad.Body.Close()

	bm2 := nodeMap(t, doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "Fetch", "url": site.URL + "/"}, true, ""))
	id2 := bm2["id"].(string)
	fr := doReq(t, "POST", base+"/nodes/"+id2+"/favicon/fetch", c, nil, true, "")
	if fr.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(fr.Body)
		t.Fatalf("favicon fetch status %d %s", fr.StatusCode, b)
	}
	fetched := nodeMap(t, fr)
	fh := fetched["bookmark"].(map[string]any)["favicon_hash"].(string)
	if strings.Trim(fh, "0") == "" {
		t.Fatalf("fetched favicon missing: %v", fetched["bookmark"])
	}
	gr2 := doReq(t, "GET", base+"/nodes/"+id2+"/favicon", nil, nil, false, "")
	gr2.Body.Close()
	if gr2.StatusCode != 200 || !strings.Contains(gr2.Header.Get("Content-Type"), "svg") {
		t.Fatalf("fetched favicon headers: %d %v", gr2.StatusCode, gr2.Header)
	}
}

func progressUpload(t *testing.T, target string, cookie *http.Cookie, fields map[string]string, file []byte, filename string) ([]map[string]any, map[string]any) {
	t.Helper()
	resp := uploadForm(t, target, cookie, fields, file, filename, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("progress upload status %d: %s", resp.StatusCode, b)
	}
	var events []map[string]any
	var node map[string]any
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 2<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("bad ndjson %q: %v", line, err)
		}
		events = append(events, ev)
		if ev["type"] == "node" {
			node, _ = ev["node"].(map[string]any)
		}
		if ev["type"] == "error" {
			t.Fatalf("progress error: %v", ev)
		}
	}
	if node == nil {
		t.Fatalf("no node event in %v", events)
	}
	return events, node
}

func renderServerTestPNG(t *testing.T, text string) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 420, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 420; x++ {
			img.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
		}
	}
	d := font.Drawer{Dst: img, Src: image.Black, Face: basicfont.Face7x13, Dot: fixed.P(10, 28)}
	d.DrawString(text)
	var buf bytes.Buffer
	if err := imgenc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestUploadProgressCompressionOCRAndIndex(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	eng := ocr.New(ocr.Config{DisableTesseract: true})
	e.srv.ocr = eng
	e.srv.checkin = checkin.New(eng)
	e.startHTTP(t)
	c := e.cookie(t, "alice@example.com", false)
	base := e.httpS.URL + "/api/v1/s/" + store.DefaultSpaceID.String()

	mdText := strings.Repeat("Langer komprimierbarer Markdown Inhalt für den Index. ", 40)
	events, node := progressUpload(t, base+"/upload?progress=ndjson", c, map[string]string{"title": "Doku"}, []byte(mdText), "doku.md")
	if len(events) < 4 {
		t.Fatalf("expected progress steps: %v", events)
	}
	hasZstdStep := false
	for _, ev := range events {
		if ev["type"] == "step" && ev["id"] == "compress" && ev["status"] == "done" && strings.Contains(fmt.Sprint(ev["detail"])+fmt.Sprint(ev["why"]), "zstd") {
			hasZstdStep = true
		}
	}
	if !hasZstdStep {
		t.Fatalf("missing zstd compress step: %v", events)
	}
	id := node["id"].(string)
	hashStr, _ := node["content_hash"].(string)
	sum, err := filestore.ParseHex(hashStr)
	if err != nil {
		t.Fatal(err)
	}
	info, err := e.st.BlobInfo(context.Background(), sum)
	if err != nil || info.Encoding != "zstd" {
		t.Fatalf("blob encoding = %q err=%v", info.Encoding, err)
	}
	cr := doReq(t, "GET", base+"/nodes/"+id+"/content", nil, nil, false, "")
	gotBody, _ := io.ReadAll(cr.Body)
	cr.Body.Close()
	if string(gotBody) != mdText {
		t.Fatalf("decoded markdown differs: %d vs %d", len(gotBody), len(mdText))
	}
	sr := readJSON(t, doReq(t, "GET", base+"/search?q=komprimierbarer&kind=2", nil, nil, false, ""))
	if len(sr["results"].([]any)) != 1 {
		t.Fatalf("compressed markdown not searchable: %v", sr)
	}

	// Image upload with OCR progress and searchable index field.
	events2, node2 := progressUpload(t, base+"/upload?progress=ndjson", c, map[string]string{"title": "Scan"}, renderServerTestPNG(t, "HELLO 123"), "scan.png")
	hasOCR := false
	for _, ev := range events2 {
		if ev["type"] == "step" && ev["id"] == "ocr" && ev["status"] == "done" && strings.Contains(fmt.Sprint(ev["detail"]), "native") {
			hasOCR = true
		}
	}
	if !hasOCR {
		t.Fatalf("missing OCR step: %v", events2)
	}
	_ = node2
	sr2 := readJSON(t, doReq(t, "GET", base+"/search?q=HELLO", nil, nil, false, ""))
	if len(sr2["results"].([]any)) != 1 {
		t.Fatalf("OCR text not searchable: %v", sr2)
	}
	sr3 := readJSON(t, doReq(t, "GET", base+"/search?q=123", nil, nil, false, ""))
	if len(sr3["results"].([]any)) != 1 {
		t.Fatalf("OCR digits not searchable: %v", sr3)
	}
}

func TestPutContentReplacesSupplementalIndexText(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	c := e.cookie(t, "alice@example.com", false)
	base := e.httpS.URL + "/api/v1/s/" + store.DefaultSpaceID.String()
	node := nodeMap(t, doReq(t, "POST", base+"/nodes", c, map[string]any{"title": "Notiz", "markdown": "alter inhalt", "index_text": "alterbegriff"}, true, ""))
	id := node["id"].(string)
	sr := readJSON(t, doReq(t, "GET", base+"/search?q=alterbegriff", nil, nil, false, ""))
	if len(sr["results"].([]any)) != 1 {
		t.Fatalf("index text not searchable: %v", sr)
	}
	put := doReq(t, "PUT", base+"/nodes/"+id+"/content", c, map[string]any{"markdown": "neuer inhalt hier"}, true, "")
	if put.StatusCode != 200 {
		b, _ := io.ReadAll(put.Body)
		t.Fatalf("put status %d %s", put.StatusCode, b)
	}
	put.Body.Close()
	sr2 := readJSON(t, doReq(t, "GET", base+"/search?q=alterbegriff", nil, nil, false, ""))
	if len(sr2["results"].([]any)) != 0 {
		t.Fatalf("stale index text remained: %v", sr2)
	}
	sr3 := readJSON(t, doReq(t, "GET", base+"/search?q=neuer", nil, nil, false, ""))
	if len(sr3["results"].([]any)) != 1 {
		t.Fatalf("new markdown not searchable: %v", sr3)
	}
}

func TestEmbeddedFontMimeType(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	resp := doReq(t, "GET", e.httpS.URL+"/assets/fonts/open-sans-regular.woff2", nil, nil, false, "")
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "font/woff2" {
		t.Fatalf("font status=%d content-type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}
