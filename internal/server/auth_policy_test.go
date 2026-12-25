package server

import (
	"io"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"paepcke.de/mindstore/internal/store"
)

func TestPublicReadWriteAuthPolicyMatrix(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	user := e.cookie(t, "alice@example.com", false)
	base := e.httpS.URL + "/api/v1/s/" + store.DefaultSpaceID.String()
	space := store.DefaultSpaceID.String()

	created := nodeMap(t, doReq(t, "POST", base+"/nodes", user, map[string]any{"title": "Public", "markdown": "# Hallo"}, true, ""))
	nodeID := created["id"].(string)

	readCases := []struct {
		name string
		path string
		body any
		want int
	}{
		{"healthz", e.httpS.URL + "/healthz", nil, http.StatusOK},
		{"config", e.httpS.URL + "/api/v1/config", nil, http.StatusOK},
		{"me", e.httpS.URL + "/api/auth/me", nil, http.StatusOK},
		{"spaces", e.httpS.URL + "/api/v1/spaces", nil, http.StatusOK},
		{"snapshot", base, nil, http.StatusOK},
		{"search", base + "/search?q=Public", nil, http.StatusOK},
		{"node", base + "/nodes/" + nodeID, nil, http.StatusOK},
		{"content", base + "/nodes/" + nodeID + "/content", nil, http.StatusOK},
		{"favicon", base + "/nodes/" + nodeID + "/favicon", nil, http.StatusNotFound},
		{"trash", base + "/trash", nil, http.StatusOK},
		{"ask", base + "/ask", map[string]any{"question": "hi"}, http.StatusServiceUnavailable},
		{"index", e.httpS.URL + "/", nil, http.StatusOK},
		{"deep-link-space", e.httpS.URL + "/s/" + space, nil, http.StatusOK},
		{"deep-link-node", e.httpS.URL + "/s/" + space + "/n/" + nodeID, nil, http.StatusOK},
		{"asset", e.httpS.URL + "/assets/app.js", nil, http.StatusOK},
		{"favicon.ico", e.httpS.URL + "/favicon.ico", nil, http.StatusOK},
	}
	for _, tc := range readCases {
		method := http.MethodGet
		if tc.body != nil {
			method = http.MethodPost
		}
		resp := doReq(t, method, tc.path, nil, tc.body, false, "")
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s %s = %d want %d (%s)", method, tc.path, resp.StatusCode, tc.want, b)
		}
	}

	events, _, cancel := openSSE(t, base+"/events?since=0", nil)
	cancel()
	events.Body.Close()

	writeCases := []struct {
		method string
		path   string
		body   any
	}{
		{"POST", e.httpS.URL + "/api/v1/spaces", map[string]any{"name": "Neu"}},
		{"PATCH", e.httpS.URL + "/api/v1/spaces/" + space, map[string]any{"name": "Neu"}},
		{"POST", base + "/nodes/" + nodeID + "/favicon", nil},
		{"POST", base + "/nodes/" + nodeID + "/favicon/fetch", nil},
		{"POST", base + "/nodes", map[string]any{"title": "x"}},
		{"PATCH", base + "/nodes/" + nodeID, map[string]any{"title": "x"}},
		{"PUT", base + "/nodes/" + nodeID + "/content", map[string]any{"markdown": "x"}},
		{"POST", base + "/nodes/" + nodeID + "/move", map[string]any{"parent_id": "", "pos": 0}},
		{"DELETE", base + "/nodes/" + nodeID, nil},
		{"POST", base + "/upload", nil},
		{"DELETE", base + "/trash", nil},
		{"POST", base + "/trash/" + uuid.NewString() + "/restore", map[string]any{}},
		{"DELETE", base + "/trash/" + uuid.NewString(), nil},
		{"POST", base + "/presence", map[string]any{"view": ""}},
		{"DELETE", base + "/presence", nil},
		{"POST", e.httpS.URL + "/api/v1/admin/maintenance", nil},
	}
	for _, tc := range writeCases {
		anon := doReq(t, tc.method, tc.path, nil, tc.body, false, "")
		b, _ := io.ReadAll(anon.Body)
		anon.Body.Close()
		if anon.StatusCode != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s = %d want 401 (%s)", tc.method, tc.path, anon.StatusCode, b)
		}
		noCSRF := doReq(t, tc.method, tc.path, user, tc.body, false, "")
		noCSRF.Body.Close()
		if noCSRF.StatusCode != http.StatusForbidden {
			t.Errorf("authenticated without CSRF %s %s = %d want 403", tc.method, tc.path, noCSRF.StatusCode)
		}
	}

	adminRead := doReq(t, "GET", e.httpS.URL+"/api/v1/admin/status", nil, nil, false, "")
	adminRead.Body.Close()
	if adminRead.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous admin status = %d want 401", adminRead.StatusCode)
	}
}
