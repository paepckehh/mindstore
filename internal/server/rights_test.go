package server

import (
	"io"
	"net/http"
	"testing"
	"time"

	"paepcke.de/mindstore/internal/store"
)

func snapshotJSON(t *testing.T, url string, cookie *http.Cookie) map[string]any {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Accept", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return readJSON(t, resp)
}

func TestRightsACLAndListsAPI(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	alice := e.cookie(t, "alice@example.com", false)
	bob := e.cookie(t, "bob@example.com", false)
	carol := e.cookie(t, "carol@example.com", false)
	admin := e.cookie(t, "admin@example.com", true)
	space := store.DefaultSpaceID.String()
	base := e.httpS.URL + "/api/v1/s/" + space

	root := nodeMap(t, doReq(t, "POST", base+"/nodes", alice, map[string]any{"title": "Root", "markdown": "# Geheim"}, true, ""))
	rootID := root["id"].(string)
	child := nodeMap(t, doReq(t, "POST", base+"/nodes", alice, map[string]any{"title": "Child", "parent_id": rootID}, true, ""))
	childID := child["id"].(string)

	// Default: public read, authenticated modify.
	if obj := snapshotJSON(t, base, nil); len(obj["nodes"].([]any)) != 2 {
		t.Fatalf("default public snapshot nodes = %d", len(obj["nodes"].([]any)))
	}
	if obj := snapshotJSON(t, base, nil); obj["permissions"].(map[string]any)[rootID] != "view" {
		t.Fatalf("anon default perm = %v", obj["permissions"])
	}
	if obj := snapshotJSON(t, base, bob); obj["permissions"].(map[string]any)[rootID] != "modify" {
		t.Fatalf("bob default perm = %v", obj["permissions"])
	}

	// Lists: public read, any authenticated creates, owner/admin edits.
	anonList := doReq(t, "POST", e.httpS.URL+"/api/v1/lists", nil, map[string]any{"name": "Nope"}, true, "")
	if anonList.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anon create list = %d", anonList.StatusCode)
	}
	anonList.Body.Close()
	createdList := doReq(t, "POST", e.httpS.URL+"/api/v1/lists", bob, map[string]any{"name": "Redaktion", "members": []string{"carol@example.com", "CAROL@example.com"}}, true, "")
	if createdList.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(createdList.Body)
		t.Fatalf("create list = %d %s", createdList.StatusCode, b)
	}
	listObj := readJSON(t, createdList)
	listID := listObj["id"].(string)
	if len(listObj["members"].([]any)) != 1 || listObj["members"].([]any)[0] != "carol@example.com" {
		t.Fatalf("list members = %v", listObj["members"])
	}
	pubLists := readJSON(t, doReq(t, "GET", e.httpS.URL+"/api/v1/lists", nil, nil, false, ""))
	if len(pubLists["lists"].([]any)) != 1 {
		t.Fatalf("public lists = %v", pubLists)
	}
	if resp := doReq(t, "PATCH", e.httpS.URL+"/api/v1/lists/"+listID, carol, map[string]any{"name": "Hack"}, true, ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-owner list patch = %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	patchResp := doReq(t, "PATCH", e.httpS.URL+"/api/v1/lists/"+listID, bob, map[string]any{"members": []string{"carol@example.com", "dave@example.com"}}, true, "")
	if patchResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(patchResp.Body)
		t.Fatalf("owner list patch = %d %s", patchResp.StatusCode, b)
	}
	patchResp.Body.Close()

	// Restrict root to alice admin, bob view, list modify.
	putACL := doReq(t, "PUT", base+"/nodes/"+rootID+"/acl", alice, map[string]any{"entries": []map[string]any{
		{"principal": "user:alice@example.com", "permission": "admin"},
		{"principal": "user:bob@example.com", "permission": "view"},
		{"principal": "list:" + listID, "permission": "modify"},
	}}, true, "")
	if putACL.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(putACL.Body)
		t.Fatalf("put acl = %d %s", putACL.StatusCode, b)
	}
	putACL.Body.Close()
	if r := doReq(t, "GET", base+"/nodes/"+rootID+"/acl", alice, nil, false, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("get acl alice = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doReq(t, "GET", base+"/nodes/"+rootID+"/acl", bob, nil, false, ""); r.StatusCode != http.StatusForbidden {
		t.Fatalf("get acl bob = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doReq(t, "GET", base+"/nodes/"+rootID+"/acl", nil, nil, false, ""); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("get acl anon = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doReq(t, "PUT", base+"/nodes/"+childID+"/acl", alice, map[string]any{"entries": []any{}}, true, ""); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("acl on child = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}

	// Hidden root: anonymous reads disappear everywhere.
	anonSnap := snapshotJSON(t, base, nil)
	if len(anonSnap["nodes"].([]any)) != 0 || len(anonSnap["permissions"].(map[string]any)) != 0 {
		t.Fatalf("hidden anon snapshot = %v", anonSnap)
	}
	for _, path := range []string{base + "/nodes/" + rootID, base + "/nodes/" + childID, base + "/nodes/" + childID + "/content"} {
		r := doReq(t, "GET", path, nil, nil, false, "")
		if r.StatusCode != http.StatusNotFound {
			t.Fatalf("hidden GET %s = %d want 404", path, r.StatusCode)
		}
		r.Body.Close()
	}
	if sr := readJSON(t, doReq(t, "GET", base+"/search?q=Geheim", nil, nil, false, "")); len(sr["results"].([]any)) != 0 {
		t.Fatalf("hidden search = %v", sr)
	}
	if tr := readJSON(t, doReq(t, "GET", base+"/trash", nil, nil, false, "")); len(tr["items"].([]any)) != 0 {
		t.Fatalf("trash leak = %v", tr)
	}

	// Bob can view but not modify; list member carol can modify but not delete.
	bobSnap := snapshotJSON(t, base, bob)
	if len(bobSnap["nodes"].([]any)) != 2 || bobSnap["permissions"].(map[string]any)[rootID] != "view" {
		t.Fatalf("bob snapshot = %v", bobSnap)
	}
	carolSnap := snapshotJSON(t, base, carol)
	if len(carolSnap["nodes"].([]any)) != 2 || carolSnap["permissions"].(map[string]any)[rootID] != "modify" {
		t.Fatalf("carol snapshot = %v", carolSnap)
	}
	if r := doReq(t, "POST", base+"/nodes", bob, map[string]any{"title": "No", "parent_id": rootID}, true, ""); r.StatusCode != http.StatusForbidden {
		t.Fatalf("view-only create = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doReq(t, "POST", base+"/nodes", carol, map[string]any{"title": "Yes", "parent_id": rootID}, true, ""); r.StatusCode != http.StatusCreated {
		t.Fatalf("list modify create = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doReq(t, "DELETE", base+"/nodes/"+childID, carol, nil, true, ""); r.StatusCode != http.StatusForbidden {
		t.Fatalf("modify delete = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doReq(t, "DELETE", base+"/nodes/"+childID, alice, nil, true, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("admin delete = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}

	// Deleting the list removes its ACL grant; carol loses modify.
	delList := doReq(t, "DELETE", e.httpS.URL+"/api/v1/lists/"+listID, bob, nil, true, "")
	if delList.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(delList.Body)
		t.Fatalf("delete list = %d %s", delList.StatusCode, b)
	}
	delList.Body.Close()
	if cs := snapshotJSON(t, base, carol); len(cs["nodes"].([]any)) != 0 {
		t.Fatalf("carol after list delete = %v", cs)
	}
	aclAfter := readJSON(t, doReq(t, "GET", base+"/nodes/"+rootID+"/acl", alice, nil, false, ""))
	for _, e := range aclAfter["entries"].([]any) {
		if _, ok := e.(map[string]any)["principal"].(string); ok && e.(map[string]any)["principal"].(string) == "list:"+listID {
			t.Fatalf("deleted list still in acl: %v", aclAfter)
		}
	}

	// Explicit empty ACL locks everyone except global admin.
	if r := doReq(t, "PUT", base+"/nodes/"+rootID+"/acl", alice, map[string]any{"entries": []any{}}, true, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("empty acl = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doReq(t, "PUT", base+"/nodes/"+rootID+"/acl", alice, map[string]any{"entries": []any{}}, true, ""); r.StatusCode != http.StatusNotFound {
		t.Fatalf("locked-out alice acl = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doReq(t, "PUT", base+"/nodes/"+rootID+"/acl", admin, map[string]any{"entries": []map[string]any{{"principal": "public", "permission": "view"}}}, true, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("admin restore acl = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}

	// Trash permission: bob cannot restore/purge; alice (no longer admin here) would be global admin only.
	_ = admin
}

func TestRightsTrashAndSSEFiltering(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	alice := e.cookie(t, "alice@example.com", false)
	bob := e.cookie(t, "bob@example.com", false)
	admin := e.cookie(t, "admin@example.com", true)
	base := e.httpS.URL + "/api/v1/s/" + store.DefaultSpaceID.String()

	root := nodeMap(t, doReq(t, "POST", base+"/nodes", alice, map[string]any{"title": "Wurzel"}, true, ""))
	rootID := root["id"].(string)
	// Restrict to alice admin + bob view.
	if r := doReq(t, "PUT", base+"/nodes/"+rootID+"/acl", alice, map[string]any{"entries": []map[string]any{
		{"principal": "user:alice@example.com", "permission": "admin"},
		{"principal": "user:bob@example.com", "permission": "view"},
	}}, true, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("set acl = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	child := nodeMap(t, doReq(t, "POST", base+"/nodes", alice, map[string]any{"title": "Kind", "parent_id": rootID}, true, ""))
	childID := child["id"].(string)

	// Trash visibility/restore by ACL.
	delResp := doReq(t, "DELETE", base+"/nodes/"+childID, alice, nil, true, "")
	if delResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(delResp.Body)
		t.Fatalf("delete child = %d %s", delResp.StatusCode, b)
	}
	delObj := readJSON(t, delResp)
	trashID := delObj["trash_id"].(string)
	if tr := readJSON(t, doReq(t, "GET", base+"/trash", nil, nil, false, "")); len(tr["items"].([]any)) != 0 {
		t.Fatalf("anon trash leak = %v", tr)
	}
	if tr := readJSON(t, doReq(t, "GET", base+"/trash", bob, nil, false, "")); len(tr["items"].([]any)) != 1 {
		t.Fatalf("bob view trash = %v", tr)
	}
	if r := doReq(t, "POST", base+"/trash/"+trashID+"/restore", bob, map[string]any{}, true, ""); r.StatusCode != http.StatusForbidden {
		t.Fatalf("bob restore = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doReq(t, "DELETE", base+"/trash/"+trashID, bob, nil, true, ""); r.StatusCode != http.StatusForbidden {
		t.Fatalf("bob purge = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doReq(t, "POST", base+"/trash/"+trashID+"/restore", alice, map[string]any{}, true, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("alice restore = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}

	// SSE: hidden root events must not reach anonymous subscribers.
	seqBefore := int(snapshotJSON(t, base, nil)["seq"].(float64))
	anonResp, anonReader, anonCancel := openSSE(t, base+"/events?since="+itoa(seqBefore), nil)
	defer func() { anonCancel(); anonResp.Body.Close() }()
	if f := readSSE(t, anonReader, 2*time.Second); f.Event != "hello" {
		t.Fatalf("anon hello = %+v", f)
	}
	bobResp, bobReader, bobCancel := openSSE(t, base+"/events?since="+itoa(seqBefore), bob)
	defer func() { bobCancel(); bobResp.Body.Close() }()
	if f := readSSE(t, bobReader, 2*time.Second); f.Event != "hello" {
		t.Fatalf("bob hello = %+v", f)
	}
	hiddenChild := nodeMap(t, doReq(t, "POST", base+"/nodes", alice, map[string]any{"title": "Versteckt", "parent_id": rootID}, true, ""))
	hiddenID := hiddenChild["id"].(string)
	var bobEv sseFrame
	for i := 0; i < 5; i++ {
		bobEv = readSSE(t, bobReader, 2*time.Second)
		if bobEv.Event == "node.upsert" {
			break
		}
	}
	if bobEv.Event != "node.upsert" || bobEv.Data["data"].(map[string]any)["id"] != hiddenID {
		t.Fatalf("bob event = %+v", bobEv)
	}
	publicRoot := nodeMap(t, doReq(t, "POST", base+"/nodes", alice, map[string]any{"title": "Öffentlich"}, true, ""))
	publicID := publicRoot["id"].(string)
	anonEv := readSSE(t, anonReader, 2*time.Second)
	if anonEv.Event != "node.upsert" || anonEv.Data["data"].(map[string]any)["id"] != publicID {
		t.Fatalf("anon received hidden event or wrong event: %+v", anonEv)
	}
	if obj := snapshotJSON(t, base, nil); len(obj["nodes"].([]any)) != 1 {
		t.Fatalf("anon snapshot after events = %v", obj)
	}
	_ = admin
}

func TestRightsTrashRestoreRootACLAndEmptyTrash(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t, false)
	e.startHTTP(t)
	alice := e.cookie(t, "alice@example.com", false)
	admin := e.cookie(t, "admin@example.com", true)
	bob := e.cookie(t, "bob@example.com", false)
	base := e.httpS.URL + "/api/v1/s/" + store.DefaultSpaceID.String()
	root := nodeMap(t, doReq(t, "POST", base+"/nodes", alice, map[string]any{"title": "W"}, true, ""))
	rootID := root["id"].(string)
	if r := doReq(t, "PUT", base+"/nodes/"+rootID+"/acl", alice, map[string]any{"entries": []map[string]any{
		{"principal": "user:alice@example.com", "permission": "admin"},
	}}, true, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("acl = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	dr := doReq(t, "DELETE", base+"/nodes/"+rootID, alice, nil, true, "")
	if dr.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(dr.Body)
		t.Fatalf("delete root = %d %s", dr.StatusCode, b)
	}
	delObj := readJSON(t, dr)
	trashID := delObj["trash_id"].(string)
	if tr := readJSON(t, doReq(t, "GET", base+"/trash", nil, nil, false, "")); len(tr["items"].([]any)) != 0 {
		t.Fatalf("hidden trash visible = %v", tr)
	}
	if r := doReq(t, "POST", base+"/trash/"+trashID+"/restore", alice, map[string]any{}, true, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("restore root = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if obj := snapshotJSON(t, base, alice); obj["permissions"].(map[string]any)[rootID] != "admin" {
		t.Fatalf("restored acl perms = %v", obj)
	}
	if obj := snapshotJSON(t, base, nil); len(obj["nodes"].([]any)) != 0 {
		t.Fatalf("restored restricted root leaked = %v", obj)
	}
	// Delete again and empty trash as non-admin with hidden item: forbidden; global admin succeeds.
	dr2 := doReq(t, "DELETE", base+"/nodes/"+rootID, alice, nil, true, "")
	if dr2.StatusCode != http.StatusOK {
		t.Fatalf("delete root 2 = %d", dr2.StatusCode)
	}
	dr2.Body.Close()
	if r := doReq(t, "DELETE", base+"/trash", bob, nil, true, ""); r.StatusCode != http.StatusForbidden {
		t.Fatalf("bob empty hidden trash = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if r := doReq(t, "DELETE", base+"/trash", admin, nil, true, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("admin empty trash = %d", r.StatusCode)
	} else {
		r.Body.Close()
	}
	if tr := readJSON(t, doReq(t, "GET", base+"/trash", admin, nil, false, "")); len(tr["items"].([]any)) != 0 {
		t.Fatalf("trash not emptied = %v", tr)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
