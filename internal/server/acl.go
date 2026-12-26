package server

import (
	"net/http"

	"github.com/google/uuid"

	"paepcke.de/mindstore/internal/auth"
	"paepcke.de/mindstore/internal/store"
)

func (s *Server) actorOf(sess *auth.Session) (string, bool) {
	if sess == nil {
		return "", false
	}
	return sess.Email, sess.Admin(s.cfg.OIDCAdminGroup)
}

func (s *Server) rootPerms(space uuid.UUID, img *store.Image, sess *auth.Session) map[uuid.UUID]store.Permission {
	out := map[uuid.UUID]store.Permission{}
	if img == nil {
		return out
	}
	actor, admin := s.actorOf(sess)
	for _, r := range img.Roots {
		perm := s.st.RootPermission(space, r.ID, actor, admin)
		if perm >= store.PermView {
			out[r.ID] = perm
		}
	}
	return out
}

func (s *Server) visibleCounts(space uuid.UUID, img *store.Image, sess *auth.Session) (nodes, roots int) {
	if img == nil {
		return 0, 0
	}
	perms := s.rootPerms(space, img, sess)
	roots = len(perms)
	var walk func(*store.Node)
	walk = func(n *store.Node) {
		nodes++
		for _, c := range img.Children[n.ID] {
			walk(c)
		}
	}
	for _, r := range img.Roots {
		if perms[r.ID] >= store.PermView {
			walk(r)
		}
	}
	return nodes, roots
}

func (s *Server) visibleNodes(img *store.Image, perms map[uuid.UUID]store.Permission) []*store.Node {
	if img == nil {
		return nil
	}
	visible := map[uuid.UUID]bool{}
	var collect func(*store.Node)
	collect = func(n *store.Node) {
		visible[n.ID] = true
		for _, c := range img.Children[n.ID] {
			collect(c)
		}
	}
	for _, r := range img.Roots {
		if perms[r.ID] >= store.PermView {
			collect(r)
		}
	}
	out := make([]*store.Node, 0, len(visible))
	for _, n := range img.Ordered() {
		if visible[n.ID] {
			out = append(out, n)
		}
	}
	return out
}

func (s *Server) permsJSON(perms map[uuid.UUID]store.Permission) map[string]string {
	out := make(map[string]string, len(perms))
	for id, p := range perms {
		out[id.String()] = p.String()
	}
	return out
}

func (s *Server) nodeLevel(space uuid.UUID, img *store.Image, nodeID uuid.UUID, sess *auth.Session) (uuid.UUID, store.Permission) {
	actor, admin := s.actorOf(sess)
	root, perm := s.st.NodePermission(space, nodeID, actor, admin)
	if img != nil {
		if root == uuid.Nil {
			root = img.RootOf(nodeID)
		}
	}
	return root, perm
}

func (s *Server) canViewNode(space uuid.UUID, img *store.Image, nodeID uuid.UUID, sess *auth.Session) bool {
	if img == nil {
		return false
	}
	if _, ok := img.Nodes[nodeID]; !ok {
		return false
	}
	_, perm := s.nodeLevel(space, img, nodeID, sess)
	return perm >= store.PermView
}

func (s *Server) requireNodeLevel(w http.ResponseWriter, space uuid.UUID, img *store.Image, nodeID uuid.UUID, sess *auth.Session, need store.Permission) (uuid.UUID, store.Permission, bool) {
	if img == nil {
		writeErr(w, http.StatusNotFound, "space not found")
		return uuid.Nil, store.PermNone, false
	}
	if _, ok := img.Nodes[nodeID]; !ok {
		writeErr(w, http.StatusNotFound, "node not found")
		return uuid.Nil, store.PermNone, false
	}
	root, perm := s.nodeLevel(space, img, nodeID, sess)
	if perm < store.PermView {
		writeErr(w, http.StatusNotFound, "node not found")
		return uuid.Nil, perm, false
	}
	if perm < need {
		writeErr(w, http.StatusForbidden, "forbidden")
		return root, perm, false
	}
	return root, perm, true
}

func (s *Server) requireParentModify(w http.ResponseWriter, space uuid.UUID, img *store.Image, parent uuid.UUID, sess *auth.Session) bool {
	if parent == uuid.Nil {
		return true
	}
	_, _, ok := s.requireNodeLevel(w, space, img, parent, sess, store.PermModify)
	return ok
}

func (s *Server) trashItemPerm(item *store.TrashItem, sess *auth.Session) store.Permission {
	actor, admin := s.actorOf(sess)
	return s.st.ACLPermission(item.ACL, item.RootCreatedBy, actor, admin)
}

func (s *Server) findTrashItem(r *http.Request, space, trashID uuid.UUID, sess *auth.Session) (*store.TrashItem, store.Permission, bool) {
	items, err := s.st.ListTrash(r.Context(), space)
	if err != nil {
		writeStoreErr(writeErrRecorder{}, err)
		return nil, store.PermNone, false
	}
	for _, it := range items {
		if it.ID == trashID {
			return it, s.trashItemPerm(it, sess), true
		}
	}
	return nil, store.PermNone, false
}

type writeErrRecorder struct{}

func (writeErrRecorder) Header() http.Header       { return http.Header{} }
func (writeErrRecorder) Write([]byte) (int, error) { return 0, nil }
func (writeErrRecorder) WriteHeader(int)           {}

func (s *Server) handleListLists(w http.ResponseWriter, r *http.Request) {
	lists, err := s.st.ListUserLists(r.Context())
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if lists == nil {
		lists = []*store.UserList{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"lists": lists})
}

func (s *Server) handleGetList(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("list"))
	if err != nil || id == uuid.Nil {
		writeErr(w, http.StatusBadRequest, "invalid list id")
		return
	}
	list, err := s.st.GetUserList(r.Context(), id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateList(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	var req struct {
		Name    string   `json:"name"`
		Members []string `json:"members"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	op := &store.Op{
		Type: store.OpCreateList, Actor: sess.Email, ActorAdmin: sess.Admin(s.cfg.OIDCAdminGroup),
		Name: req.Name, Members: req.Members,
	}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	s.hubs.BroadcastAll("list.changed", map[string]any{"list_id": op.ResultList.ID})
	writeJSON(w, http.StatusCreated, op.ResultList)
}

func (s *Server) handleUpdateList(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("list"))
	if err != nil || id == uuid.Nil {
		writeErr(w, http.StatusBadRequest, "invalid list id")
		return
	}
	existing, err := s.st.GetUserList(r.Context(), id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	var req struct {
		Name    *string   `json:"name"`
		Members *[]string `json:"members"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	name := existing.Name
	if req.Name != nil {
		name = *req.Name
	}
	members := existing.Members
	if req.Members != nil {
		members = *req.Members
	}
	op := &store.Op{
		Type: store.OpUpdateList, Actor: sess.Email, ActorAdmin: sess.Admin(s.cfg.OIDCAdminGroup),
		ListID: id, Name: name, Members: members,
	}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	s.hubs.BroadcastAll("list.changed", map[string]any{"list_id": op.ResultList.ID})
	writeJSON(w, http.StatusOK, op.ResultList)
}

func (s *Server) handleDeleteList(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("list"))
	if err != nil || id == uuid.Nil {
		writeErr(w, http.StatusBadRequest, "invalid list id")
		return
	}
	op := &store.Op{
		Type: store.OpDeleteList, Actor: sess.Email, ActorAdmin: sess.Admin(s.cfg.OIDCAdminGroup), ListID: id,
	}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	s.hubs.BroadcastAll("list.changed", map[string]any{"list_id": id})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) aclNode(w http.ResponseWriter, r *http.Request) (uuid.UUID, *store.Image, uuid.UUID, store.Permission, bool) {
	sess := s.session(r)
	if sess == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "login_required", "message": "Anmeldung erforderlich."})
		return uuid.Nil, nil, uuid.Nil, store.PermNone, false
	}
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return uuid.Nil, nil, uuid.Nil, store.PermNone, false
	}
	id, err := uuid.Parse(r.PathValue("node"))
	if err != nil || id == uuid.Nil {
		writeErr(w, http.StatusBadRequest, "invalid node id")
		return uuid.Nil, nil, uuid.Nil, store.PermNone, false
	}
	n, ok := img.Nodes[id]
	if !ok {
		writeErr(w, http.StatusNotFound, "node not found")
		return uuid.Nil, nil, uuid.Nil, store.PermNone, false
	}
	if n.Parent != uuid.Nil {
		writeErr(w, http.StatusBadRequest, "acl only on root nodes")
		return uuid.Nil, nil, uuid.Nil, store.PermNone, false
	}
	root, perm, ok := s.requireNodeLevel(w, space, img, id, sess, store.PermAdmin)
	if !ok {
		return uuid.Nil, nil, uuid.Nil, store.PermNone, false
	}
	return space, img, root, perm, true
}

func (s *Server) handleGetACL(w http.ResponseWriter, r *http.Request) {
	_, img, root, perm, ok := s.aclNode(w, r)
	if !ok {
		return
	}
	entries := img.ACL[root]
	if entries == nil {
		entries = []store.ACLEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node_id": root, "entries": entries, "effective": perm.String(),
	})
}

func (s *Server) handlePutACL(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, img, root, _, ok := s.aclNode(w, r)
	if !ok {
		return
	}
	_ = img
	var req struct {
		Entries []store.ACLEntry `json:"entries"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	op := &store.Op{
		Type: store.OpSetACL, Space: space, NodeID: root, Actor: sess.Email,
		ActorAdmin: sess.Admin(s.cfg.OIDCAdminGroup), ACL: req.Entries,
	}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node_id": root, "entries": op.ACL, "effective": store.PermAdmin.String(),
	})
}
