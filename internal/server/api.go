package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	neturl "net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"paepcke.de/mindstore/internal/agent"
	"paepcke.de/mindstore/internal/checkin"
	"paepcke.de/mindstore/internal/enrich"
	"paepcke.de/mindstore/internal/filestore"
	"paepcke.de/mindstore/internal/realtime"
	"paepcke.de/mindstore/internal/search"
	"paepcke.de/mindstore/internal/store"
	"paepcke.de/mindstore/internal/version"
)

func (s *Server) handleListSpaces(w http.ResponseWriter, r *http.Request) {
	spaces, err := s.st.ListSpaces(r.Context())
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	sess := s.session(r)
	type outSpace struct {
		*store.Space
		NodeCount  int `json:"node_count"`
		RootCount  int `json:"root_count"`
		TrashCount int `json:"trash_count"`
	}
	out := make([]outSpace, 0, len(spaces))
	for _, sp := range spaces {
		o := outSpace{Space: sp}
		if img := s.st.Image(sp.ID); img != nil {
			o.NodeCount, o.RootCount = s.visibleCounts(sp.ID, img, sess)
		}
		if items, err := s.st.ListTrash(r.Context(), sp.ID); err == nil {
			for _, it := range items {
				if s.trashItemPerm(it, sess) >= store.PermView {
					o.TrashCount++
				}
			}
		}
		out = append(out, o)
	}
	writeJSON(w, http.StatusOK, map[string]any{"spaces": out})
}

func (s *Server) handleCreateSpace(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireAdmin(w, r, true)
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	op := &store.Op{Type: store.OpCreateSpace, Actor: sess.Email, Name: req.Name}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, op.ResultSpace)
}

func (s *Server) handleRenameSpace(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireAdmin(w, r, true)
	if !ok {
		return
	}
	space, err := uuid.Parse(r.PathValue("space"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid space id")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	op := &store.Op{Type: store.OpRenameSpace, Space: space, Actor: sess.Email, Name: req.Name}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, op.ResultSpace)
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	space, err := uuid.Parse(r.PathValue("space"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid space id")
		return
	}
	img := s.st.Image(space)
	if img == nil {
		writeErr(w, http.StatusNotFound, "space not found")
		return
	}
	hub := s.hubs.Hub(space)
	seq := hub.Seq()
	sp, err := s.st.GetSpace(r.Context(), space)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	sess := s.session(r)
	perms := s.rootPerms(space, img, sess)
	permsJSON := s.permsJSON(perms)
	visible := s.visibleNodes(img, perms)
	authInfo := s.auth.Me(sess)
	meta := map[string]any{
		"type":         "meta",
		"space":        sp,
		"seq":          seq,
		"nodes_count":  len(visible),
		"auth":         authInfo,
		"permissions":  permsJSON,
		"generated_at": time.Now().UTC(),
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, http.StatusOK, map[string]any{
			"space":        sp,
			"seq":          seq,
			"auth":         authInfo,
			"permissions":  permsJSON,
			"nodes":        visible,
			"generated_at": time.Now().UTC(),
		})
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Vary", "Accept")
	gz := gzip.NewWriter(w)
	defer gz.Close()
	enc := json.NewEncoder(gz)
	_ = enc.Encode(meta)
	for _, n := range visible {
		_ = enc.Encode(map[string]any{"type": "node", "node": n})
	}
	_ = enc.Encode(map[string]any{"type": "done", "seq": seq})
}

func (s *Server) handleGetNode(w http.ResponseWriter, r *http.Request) {
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid node id")
		return
	}
	n, ok := img.Nodes[id]
	if !ok || !s.canViewNode(space, img, id, s.session(r)) {
		writeErr(w, http.StatusNotFound, "node not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"node": n, "ancestors": img.Ancestors(id)})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	started := time.Now()
	allowed := s.rootPerms(space, img, s.session(r))
	qRaw := strings.TrimSpace(r.URL.Query().Get("q"))
	q := strings.ToLower(qRaw)
	kindFilter := r.URL.Query().Get("kind")
	creator := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("creator")))
	from, _ := parseTimeFilter(r.URL.Query().Get("from"), false)
	to, _ := parseTimeFilter(r.URL.Query().Get("to"), true)
	var kinds map[int]bool
	if kindFilter != "" {
		kinds = map[int]bool{}
		for _, p := range strings.Split(kindFilter, ",") {
			if v, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
				kinds[v] = true
			}
		}
	}
	type result struct {
		Node    *store.Node `json:"node"`
		Match   string      `json:"match"`
		Excerpt string      `json:"excerpt,omitempty"`
		Fields  []string    `json:"fields,omitempty"`
	}
	var results []result
	if q != "" && s.search != nil {
		if match := store.BuildFTSQuery(q); match != "" {
			_ = s.search.WaitIdle(r.Context(), 2*time.Second)
			hits, err := s.st.SearchFTS(r.Context(), space, match, store.SearchFilter{
				Kinds: kinds, Creator: creator, From: from, To: to,
			}, 2000)
			if err == nil {
				for _, h := range hits {
					n, ok := img.Nodes[h.NodeID]
					if !ok || allowed[img.RootOf(h.NodeID)] < store.PermView {
						continue
					}
					matchField, excerpt := "", ""
					for _, field := range h.Matched {
						matchField = field
						switch field {
						case "title":
							excerpt = h.Title
						case "subtitle":
							excerpt = h.Subtitle
						case "content":
							excerpt = h.Body
						case "index":
							excerpt = h.Index
						}
						if excerpt != "" {
							break
						}
					}
					if matchField == "" {
						matchField = "content"
					}
					results = append(results, result{Node: n, Match: matchField, Excerpt: excerpt, Fields: h.Matched})
					if len(results) >= 200 {
						break
					}
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"query": q, "results": nonNilResults(results), "terms": search.QueryTerms(qRaw),
					"took_ms": time.Since(started).Milliseconds(),
				})
				return
			}
			s.logger.Warn("fts search failed, falling back", "error", err)
		}
	}
	for _, n := range img.Ordered() {
		if allowed[img.RootOf(n.ID)] < store.PermView {
			continue
		}
		if kinds != nil && !kinds[int(n.Kind)] {
			continue
		}
		if creator != "" && !strings.Contains(strings.ToLower(n.CreatedBy), creator) && !strings.Contains(strings.ToLower(n.UpdatedBy), creator) {
			continue
		}
		if !from.IsZero() && n.CreatedAt.Before(from) {
			continue
		}
		if !to.IsZero() && n.CreatedAt.After(to) {
			continue
		}
		match := ""
		excerpt := ""
		if q == "" {
			match = "all"
		} else if strings.Contains(strings.ToLower(n.Title), q) {
			match = "title"
		} else if strings.Contains(strings.ToLower(n.Subtitle), q) {
			match = "subtitle"
			excerpt = n.Subtitle
		} else if n.Kind == store.KindMarkdown && !n.Content.IsZero() {
			if b, _, err := s.st.ReadContent(r.Context(), s.fs, n.Content, 256<<10); err == nil {
				text := string(b)
				if idx := strings.Index(strings.ToLower(text), q); idx >= 0 {
					match = "content"
					excerpt = excerptAround(text, idx, len(q))
				}
			}
		} else if n.Bookmark != nil && strings.Contains(strings.ToLower(n.Bookmark.URL), q) {
			match = "bookmark"
			excerpt = n.Bookmark.URL
		} else if idxText := s.st.IndexText(n); idxText != "" {
			if idx := strings.Index(strings.ToLower(idxText), q); idx >= 0 {
				match = "index"
				excerpt = excerptAround(idxText, idx, len(q))
			}
		}
		if match == "" {
			continue
		}
		results = append(results, result{Node: n, Match: match, Excerpt: excerpt})
	}
	sort.SliceStable(results, func(i, j int) bool {
		return results[i].Node.UpdatedAt.After(results[j].Node.UpdatedAt)
	})
	if len(results) > 200 {
		results = results[:200]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"query": q, "results": nonNilResults(results), "terms": search.QueryTerms(qRaw),
		"took_ms": time.Since(started).Milliseconds(),
	})
}

func nonNilResults[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

func excerptAround(text string, idx, matchLen int) string {
	start := max(0, idx-60)
	end := min(len(text), idx+matchLen+120)
	for start > 0 && !utf8.RuneStart(text[start]) {
		start--
	}
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end++
	}
	return strings.ReplaceAll(text[start:end], "\n", " ")
}

func parseTimeFilter(v string, endOfDay bool) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2006-01-02", v); err == nil {
		if endOfDay {
			return t.Add(24*time.Hour - time.Nanosecond), nil
		}
		return t, nil
	}
	return time.Time{}, errors.New("invalid time filter")
}

func truncateRunes(v string, max int) string {
	if utf8.RuneCountInString(v) <= max {
		return v
	}
	r := []rune(v)
	return string(r[:max])
}

func defaultTitleFromText(text string) string {
	line := strings.TrimSpace(strings.Split(strings.TrimSpace(text), "\n")[0])
	line = strings.TrimLeft(line, "# ")
	line = truncateRunes(line, 80)
	if line == "" {
		return "Notiz"
	}
	return line
}

func detectFile(filename, contentType string) (store.Kind, string) {
	ext := strings.ToLower(filepath.Ext(filename))
	ct := strings.TrimSpace(strings.Split(contentType, ";")[0])
	switch ext {
	case ".md", ".markdown", ".txt":
		return store.KindMarkdown, "text/markdown; charset=utf-8"
	case ".pdf":
		return store.KindPDF, "application/pdf"
	case ".doc":
		return store.KindOffice, "application/msword"
	case ".docx":
		return store.KindOffice, "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".odt":
		return store.KindOffice, "application/vnd.oasis.opendocument.text"
	case ".xls":
		return store.KindOffice, "application/vnd.ms-excel"
	case ".xlsx":
		return store.KindOffice, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".ods":
		return store.KindOffice, "application/vnd.oasis.opendocument.spreadsheet"
	case ".ppt", ".pptx", ".odp":
		return store.KindOffice, "application/octet-stream"
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg":
		if ct == "" || ct == "application/octet-stream" {
			ct = mime.TypeByExtension(ext)
		}
		if ct == "" {
			ct = "application/octet-stream"
		}
		return store.KindPlain, ct
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	return store.KindPlain, ct
}

type createNodeReq struct {
	ParentID    string          `json:"parent_id"`
	Pos         uint16          `json:"pos"`
	Kind        *int            `json:"kind"`
	Title       string          `json:"title"`
	Subtitle    string          `json:"subtitle"`
	ContentHash string          `json:"content_hash"`
	Bookmark    *store.Bookmark `json:"bookmark"`
	URL         string          `json:"url"`
	Markdown    *string         `json:"markdown"`
	Text        string          `json:"text"`
	IndexText   string          `json:"index_text"`
}

func (s *Server) handleCreateNode(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	_ = img
	var req createNodeReq
	if !decodeJSON(w, r, &req) {
		return
	}
	parent, err := parseUUID(req.ParentID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid parent id")
		return
	}
	if !s.requireParentModify(w, space, img, parent, sess) {
		return
	}
	op := &store.Op{
		Type: store.OpCreateNode, Space: space, Parent: parent, Pos: req.Pos,
		Title: req.Title, Subtitle: req.Subtitle, Actor: sess.Email,
		ActorAdmin: sess.Admin(s.cfg.OIDCAdminGroup),
		IndexText:  req.IndexText,
	}
	kind := store.KindPlain
	if req.Kind != nil {
		if *req.Kind < 0 || *req.Kind > 4 {
			writeErr(w, http.StatusBadRequest, "invalid kind")
			return
		}
		kind = store.Kind(*req.Kind)
	}
	switch {
	case req.URL != "":
		kind = store.KindBookmark
		op.Bookmark = &store.Bookmark{URL: req.URL}
		if op.Title == "" {
			if u, err := urlHost(req.URL); err == nil {
				op.Title = u
			}
		}
	case req.Markdown != nil:
		if *req.Markdown != "" {
			stored, enc := store.CompressTextContent([]byte(*req.Markdown))
			sum, size, err := s.fs.PutBytes(stored)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "store content failed")
				return
			}
			op.Content = sum
			op.ContentSize = size
			op.ContentMediaType = "text/markdown; charset=utf-8"
			op.ContentEncoding = enc
		}
		if req.Kind == nil {
			kind = store.KindMarkdown
		}
		if op.Title == "" {
			op.Title = defaultTitleFromText(*req.Markdown)
		}
	case req.Text != "":
		kind = store.KindMarkdown
		stored, enc := store.CompressTextContent([]byte(req.Text))
		sum, size, err := s.fs.PutBytes(stored)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "store content failed")
			return
		}
		op.Content = sum
		op.ContentSize = size
		op.ContentMediaType = "text/markdown; charset=utf-8"
		op.ContentEncoding = enc
		if op.Title == "" {
			op.Title = defaultTitleFromText(req.Text)
		}
	case req.ContentHash != "":
		sum, err := filestore.ParseHex(req.ContentHash)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid content_hash")
			return
		}
		if !s.fs.Exists(sum) {
			writeErr(w, http.StatusBadRequest, "content hash not found in file store")
			return
		}
		op.Content = sum
		if st, err := s.fs.Size(sum); err == nil {
			op.ContentSize = st
		}
		if info, err := s.st.BlobInfo(r.Context(), sum); err == nil {
			if info.MediaType != "" {
				op.ContentMediaType = info.MediaType
			}
			op.ContentEncoding = info.Encoding
		}
		if op.ContentMediaType == "" {
			op.ContentMediaType = "application/octet-stream"
		}
	case req.Bookmark != nil:
		kind = store.KindBookmark
		op.Bookmark = req.Bookmark
	}
	if req.Bookmark != nil && req.URL == "" {
		kind = store.KindBookmark
		op.Bookmark = req.Bookmark
	}
	op.Kind = kind
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, op.ResultNode)
}

func urlHost(raw string) (string, error) {
	u, err := neturl.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("invalid url")
	}
	return u.Host, nil
}

func (s *Server) handleUpdateNode(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid node id")
		return
	}
	existing, ok := img.Nodes[id]
	if !ok || !s.canViewNode(space, img, id, sess) {
		writeErr(w, http.StatusNotFound, "node not found")
		return
	}
	if _, _, ok := s.requireNodeLevel(w, space, img, id, sess, store.PermModify); !ok {
		return
	}
	var req struct {
		Title         *string `json:"title"`
		Subtitle      *string `json:"subtitle"`
		URL           *string `json:"url"`
		ClearBookmark bool    `json:"clear_bookmark"`
		Markdown      *string `json:"markdown"`
		IndexText     *string `json:"index_text"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	op := &store.Op{Type: store.OpUpdateNode, Space: space, NodeID: id, Actor: sess.Email, ActorAdmin: sess.Admin(s.cfg.OIDCAdminGroup)}
	if req.Title != nil {
		op.SetTitle = true
		op.Title = *req.Title
	}
	if req.Subtitle != nil {
		op.SetSubtitle = true
		op.Subtitle = *req.Subtitle
	}
	if req.ClearBookmark {
		op.SetBookmark = true
		op.Bookmark = nil
	} else if req.URL != nil {
		op.SetBookmark = true
		bm := &store.Bookmark{URL: *req.URL, CheckedAt: time.Now().UTC()}
		if existing.Bookmark != nil && strings.TrimSpace(existing.Bookmark.URL) == strings.TrimSpace(*req.URL) {
			bm.Favicon = existing.Bookmark.Favicon
		} else {
			op.SetIndex = true
			op.IndexText = ""
		}
		op.Bookmark = bm
	}
	if req.Markdown != nil {
		op.SetContent = true
		if *req.Markdown != "" {
			stored, enc := store.CompressTextContent([]byte(*req.Markdown))
			sum, size, err := s.fs.PutBytes(stored)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "store content failed")
				return
			}
			op.Content = sum
			op.ContentSize = size
			op.ContentMediaType = "text/markdown; charset=utf-8"
			op.ContentEncoding = enc
		}
	}
	if req.IndexText != nil {
		op.SetIndex = true
		op.IndexText = *req.IndexText
	}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, op.ResultNode)
}

func (s *Server) handlePutContent(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid node id")
		return
	}
	if _, ok := img.Nodes[id]; !ok || !s.canViewNode(space, img, id, sess) {
		writeErr(w, http.StatusNotFound, "node not found")
		return
	}
	if _, _, ok := s.requireNodeLevel(w, space, img, id, sess, store.PermModify); !ok {
		return
	}
	op := &store.Op{Type: store.OpUpdateNode, Space: space, NodeID: id, Actor: sess.Email, ActorAdmin: sess.Admin(s.cfg.OIDCAdminGroup), SetContent: true}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	switch {
	case strings.HasPrefix(ct, "multipart/form-data"):
		r.Body = http.MaxBytesReader(w, r.Body, maxUploadBody)
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid multipart body")
			return
		}
		defer r.MultipartForm.RemoveAll()
		f, hdr, err := r.FormFile("file")
		if err != nil {
			writeErr(w, http.StatusBadRequest, "missing file field")
			return
		}
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, maxUploadBody+1))
		if err != nil || len(raw) > maxUploadBody {
			writeErr(w, http.StatusBadRequest, "read file failed")
			return
		}
		kind, media := detectFile(hdr.Filename, hdr.Header.Get("Content-Type"))
		res, perr := s.checkin.Process(r.Context(), kind, media, raw, nil)
		if perr != nil {
			writeErr(w, http.StatusInternalServerError, "process content failed")
			return
		}
		sum, size, err := s.fs.PutBytes(res.Data)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "store content failed")
			return
		}
		op.Content = sum
		op.ContentSize = size
		op.ContentMediaType = res.Media
		op.ContentEncoding = res.Encoding
		op.SetIndex = true
		op.IndexText = res.IndexText
	case strings.HasPrefix(ct, "application/json"):
		var req struct {
			Markdown *string `json:"markdown"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if req.Markdown == nil {
			writeErr(w, http.StatusBadRequest, "markdown field required")
			return
		}
		if *req.Markdown != "" {
			stored, enc := store.CompressTextContent([]byte(*req.Markdown))
			sum, size, err := s.fs.PutBytes(stored)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "store content failed")
				return
			}
			op.Content = sum
			op.ContentSize = size
			op.ContentMediaType = "text/markdown; charset=utf-8"
			op.ContentEncoding = enc
		}
		op.SetIndex = true
		op.IndexText = ""
	default:
		r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
		b, err := io.ReadAll(r.Body)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "read body failed")
			return
		}
		if len(b) > 0 {
			stored, enc := store.CompressTextContent(b)
			sum, size, err := s.fs.PutBytes(stored)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "store content failed")
				return
			}
			op.Content = sum
			op.ContentSize = size
			op.ContentMediaType = "text/markdown; charset=utf-8"
			op.ContentEncoding = enc
		}
		op.SetIndex = true
		op.IndexText = ""
	}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, op.ResultNode)
}

func (s *Server) handleMoveNode(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid node id")
		return
	}
	if _, _, ok := s.requireNodeLevel(w, space, img, id, sess, store.PermView); !ok {
		return
	}
	var req struct {
		ParentID string `json:"parent_id"`
		Pos      uint16 `json:"pos"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	parent, err := parseUUID(req.ParentID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid parent id")
		return
	}
	if parent != uuid.Nil {
		if _, ok := img.Nodes[parent]; !ok {
			writeErr(w, http.StatusNotFound, "parent not found")
			return
		}
		if _, perm := s.nodeLevel(space, img, parent, sess); perm < store.PermView {
			writeErr(w, http.StatusNotFound, "parent not found")
			return
		}
	}
	op := &store.Op{Type: store.OpMoveNode, Space: space, NodeID: id, Parent: parent, Pos: req.Pos, Actor: sess.Email, ActorAdmin: sess.Admin(s.cfg.OIDCAdminGroup)}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, op.ResultNode)
}

func (s *Server) handleDeleteNode(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid node id")
		return
	}
	if _, _, ok := s.requireNodeLevel(w, space, img, id, sess, store.PermAdmin); !ok {
		return
	}
	op := &store.Op{Type: store.OpDeleteNode, Space: space, NodeID: id, Actor: sess.Email, ActorAdmin: sess.Admin(s.cfg.OIDCAdminGroup)}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"trash_id":      op.ResultTrashID,
		"subtree_count": op.ResultTrashItem.SubtreeCount,
		"item":          op.ResultTrashItem,
	})
}

func (s *Server) handleListTrash(w http.ResponseWriter, r *http.Request) {
	space, _, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	items, err := s.st.ListTrash(r.Context(), space)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	sess := s.session(r)
	out := make([]*store.TrashItem, 0, len(items))
	for _, it := range items {
		if s.trashItemPerm(it, sess) >= store.PermView {
			out = append(out, it)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil || r.ContentLength == 0 {
		return true
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBody)
	err := json.NewDecoder(r.Body).Decode(dst)
	if errors.Is(err, io.EOF) {
		return true
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func (s *Server) handleRestoreTrash(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	trashID, err := uuid.Parse(r.PathValue("trash"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid trash id")
		return
	}
	items, err := s.st.ListTrash(r.Context(), space)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	var item *store.TrashItem
	for _, it := range items {
		if it.ID == trashID {
			item = it
			break
		}
	}
	if item == nil {
		writeErr(w, http.StatusNotFound, "trash item not found")
		return
	}
	perm := s.trashItemPerm(item, sess)
	if perm < store.PermView {
		writeErr(w, http.StatusNotFound, "trash item not found")
		return
	}
	if perm < store.PermAdmin {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	var req struct {
		ParentID *string `json:"parent_id"`
		Pos      uint16  `json:"pos"`
	}
	if !decodeOptionalJSON(w, r, &req) {
		return
	}
	op := &store.Op{Type: store.OpRestoreTrash, Space: space, TrashID: trashID, TargetPos: req.Pos, Actor: sess.Email, ActorAdmin: sess.Admin(s.cfg.OIDCAdminGroup)}
	if req.ParentID != nil {
		parent, err := parseUUID(*req.ParentID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid parent id")
			return
		}
		op.UseTargetParent = true
		op.TargetParent = parent
		if parent != uuid.Nil {
			if _, _, ok := s.requireNodeLevel(w, space, img, parent, sess, store.PermAdmin); !ok {
				return
			}
		}
	}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"node": op.ResultNode, "restored": len(op.ResultNodes)})
}

func (s *Server) handlePurgeTrash(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, _, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	trashID, err := uuid.Parse(r.PathValue("trash"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid trash id")
		return
	}
	items, err := s.st.ListTrash(r.Context(), space)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	var item *store.TrashItem
	for _, it := range items {
		if it.ID == trashID {
			item = it
			break
		}
	}
	if item == nil {
		writeErr(w, http.StatusNotFound, "trash item not found")
		return
	}
	perm := s.trashItemPerm(item, sess)
	if perm < store.PermView {
		writeErr(w, http.StatusNotFound, "trash item not found")
		return
	}
	if perm < store.PermAdmin {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	op := &store.Op{Type: store.OpPurgeTrash, Space: space, TrashID: trashID, Actor: sess.Email, ActorAdmin: sess.Admin(s.cfg.OIDCAdminGroup)}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"purged": op.ResultCount})
}

func (s *Server) handleEmptyTrash(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, _, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	items, err := s.st.ListTrash(r.Context(), space)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	for _, it := range items {
		perm := s.trashItemPerm(it, sess)
		if perm < store.PermView {
			continue
		}
		if perm < store.PermAdmin {
			writeErr(w, http.StatusForbidden, "forbidden")
			return
		}
	}
	op := &store.Op{Type: store.OpPurgeTrash, Space: space, Actor: sess.Email, ActorAdmin: sess.Admin(s.cfg.OIDCAdminGroup)}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"purged": op.ResultCount})
}

func wantsProgress(r *http.Request) bool {
	return r.URL.Query().Get("progress") == "ndjson" || strings.Contains(r.Header.Get("Accept"), "application/x-ndjson")
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	progress := wantsProgress(r)
	var send func(any) error
	emit := func(st checkin.Step) {}
	fail := func(status int, msg string) {
		if progress {
			if send != nil {
				_ = send(map[string]any{"type": "error", "error": msg, "status": status})
			}
			return
		}
		writeErr(w, status, msg)
	}
	if progress {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		enc := json.NewEncoder(w)
		send = func(v any) error {
			if err := enc.Encode(v); err != nil {
				return err
			}
			if flusher != nil {
				flusher.Flush()
			}
			return nil
		}
		emit = func(st checkin.Step) {
			st.Type = "step"
			_ = send(st)
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBody)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		fail(http.StatusBadRequest, "invalid multipart upload")
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	parent, err := parseUUID(r.FormValue("parent_id"))
	if err != nil {
		fail(http.StatusBadRequest, "invalid parent id")
		return
	}
	if parent != uuid.Nil {
		if _, ok := img.Nodes[parent]; !ok {
			fail(http.StatusNotFound, "parent not found")
			return
		}
		if _, perm := s.nodeLevel(space, img, parent, sess); perm < store.PermModify {
			if perm < store.PermView {
				fail(http.StatusNotFound, "parent not found")
			} else {
				fail(http.StatusForbidden, "forbidden")
			}
			return
		}
	}
	pos64, _ := strconv.ParseUint(r.FormValue("pos"), 10, 16)
	op := &store.Op{
		Type: store.OpCreateNode, Space: space, Parent: parent, Pos: uint16(pos64),
		Title: strings.TrimSpace(r.FormValue("title")), Subtitle: r.FormValue("subtitle"), Actor: sess.Email,
		ActorAdmin: sess.Admin(s.cfg.OIDCAdminGroup),
	}
	file, hdr, fileErr := r.FormFile("file")
	if fileErr == nil {
		defer file.Close()
		emit(checkin.Step{ID: "receive", Label: "Datei empfangen", Status: "running"})
		raw, rerr := io.ReadAll(io.LimitReader(file, maxUploadBody+1))
		if rerr != nil || len(raw) > maxUploadBody {
			emit(checkin.Step{ID: "receive", Label: "Datei empfangen", Status: "error", Detail: "Datei zu groß oder unlesbar"})
			fail(http.StatusBadRequest, "read upload failed")
			return
		}
		emit(checkin.Step{ID: "receive", Label: "Datei empfangen", Status: "done", Detail: fmt.Sprintf("%s · %d Bytes", hdr.Filename, len(raw)), Why: "Upload vollständig empfangen"})
		kind, media := detectFile(hdr.Filename, hdr.Header.Get("Content-Type"))
		emit(checkin.Step{ID: "detect", Label: "Dateityp erkennen", Status: "done", Detail: media, Why: hdr.Filename})
		res, perr := s.checkin.Process(r.Context(), kind, media, raw, emit)
		if perr != nil {
			emit(checkin.Step{ID: "process", Label: "Aufbereiten", Status: "error", Detail: perr.Error()})
			fail(http.StatusInternalServerError, "process upload failed")
			return
		}
		sum, size, err := s.fs.PutBytes(res.Data)
		if err != nil {
			emit(checkin.Step{ID: "store", Label: "Datei speichern", Status: "error", Detail: "Filestore nicht verfügbar"})
			fail(http.StatusInternalServerError, "store content failed")
			return
		}
		op.Kind = kind
		op.Content = sum
		op.ContentSize = size
		op.ContentMediaType = res.Media
		op.ContentEncoding = res.Encoding
		op.IndexText = res.IndexText
		if op.Title == "" {
			base := filepath.Base(hdr.Filename)
			op.Title = truncateRunes(strings.TrimSuffix(base, filepath.Ext(base)), 256)
			if op.Title == "" {
				op.Title = "Datei"
			}
		}
	} else if rawURL := strings.TrimSpace(r.FormValue("url")); rawURL != "" {
		emit(checkin.Step{ID: "receive", Label: "Lesezeichen prüfen", Status: "running"})
		op.Kind = store.KindBookmark
		op.Bookmark = &store.Bookmark{URL: rawURL, CheckedAt: time.Now().UTC()}
		if op.Title == "" {
			if h, err := urlHost(rawURL); err == nil {
				op.Title = h
			} else {
				op.Title = "Lesezeichen"
			}
		}
		emit(checkin.Step{ID: "receive", Label: "Lesezeichen prüfen", Status: "done", Detail: rawURL, Why: "URL für Favicon- und Metadaten-Abruf"})
	} else if text := r.FormValue("text"); text != "" {
		emit(checkin.Step{ID: "receive", Label: "Text empfangen", Status: "done", Detail: fmt.Sprintf("%d Zeichen", len([]rune(text))), Why: "Eingabe als Markdown-Knoten"})
		res, perr := s.checkin.Process(r.Context(), store.KindMarkdown, "text/markdown; charset=utf-8", []byte(text), emit)
		if perr != nil {
			fail(http.StatusInternalServerError, "process text failed")
			return
		}
		sum, size, err := s.fs.PutBytes(res.Data)
		if err != nil {
			fail(http.StatusInternalServerError, "store content failed")
			return
		}
		op.Kind = store.KindMarkdown
		op.Content = sum
		op.ContentSize = size
		op.ContentMediaType = res.Media
		op.ContentEncoding = res.Encoding
		if op.Title == "" {
			op.Title = defaultTitleFromText(text)
		}
	} else {
		fail(http.StatusBadRequest, "file, url or text required")
		return
	}
	emit(checkin.Step{ID: "save", Label: "Im Mindspace speichern", Status: "running"})
	if err := s.st.Do(r.Context(), op); err != nil {
		emit(checkin.Step{ID: "save", Label: "Im Mindspace speichern", Status: "error", Detail: err.Error()})
		if progress {
			_ = send(map[string]any{"type": "error", "error": err.Error(), "status": storeErrStatus(err)})
		} else {
			writeStoreErr(w, err)
		}
		return
	}
	node := op.ResultNode
	emit(checkin.Step{ID: "save", Label: "Im Mindspace speichern", Status: "done", Detail: node.ID.String(), Why: "Zentraler Write-Queue-Commit, sofort im RAM-Bild und FTS5-Index"})
	if progress && node.Kind == store.KindBookmark && s.enrich != nil {
		emit(checkin.Step{ID: "enrich", Label: "Favicon & Metadaten laden", Status: "running"})
		if updated, err := s.enrich.EnrichBookmark(r.Context(), space, node.ID); err == nil && updated != nil {
			node = updated
			emit(checkin.Step{ID: "enrich", Label: "Favicon & Metadaten laden", Status: "done", Detail: "Favicon, llms.txt, Sitemap und Indexseiten ausgewertet", Why: "Lesezeichen-Karte mit Favicon und Suchbegriffen"})
		} else {
			detail := "nicht erreichbar"
			if err != nil {
				detail = err.Error()
			}
			emit(checkin.Step{ID: "enrich", Label: "Favicon & Metadaten laden", Status: "done", Detail: detail, Why: "Abruf übersprungen, Lesezeichen trotzdem gespeichert"})
		}
	}
	if progress {
		_ = send(map[string]any{"type": "node", "node": node})
		return
	}
	writeJSON(w, http.StatusCreated, node)
}

func (s *Server) handleContent(w http.ResponseWriter, r *http.Request) {
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid node id")
		return
	}
	n, ok := img.Nodes[id]
	if !ok || !s.canViewNode(space, img, id, s.session(r)) {
		writeErr(w, http.StatusNotFound, "node not found")
		return
	}
	if n.Content.IsZero() {
		writeErr(w, http.StatusNotFound, "node has no content")
		return
	}
	info, _ := s.st.BlobInfo(r.Context(), n.Content)
	f, err := s.fs.Open(n.Content)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeErr(w, http.StatusNotFound, "content file missing")
			return
		}
		writeErr(w, http.StatusInternalServerError, "open content failed")
		return
	}
	defer f.Close()
	media := info.MediaType
	if media == "" {
		switch n.Kind {
		case store.KindPDF:
			media = "application/pdf"
		case store.KindMarkdown:
			media = "text/markdown; charset=utf-8"
		default:
			media = "application/octet-stream"
		}
	}
	filename := safeFilename(n.Title) + extensionForMedia(media)
	download := r.URL.Query().Get("download") == "1"
	inline := r.URL.Query().Get("inline") == "1" || (n.Kind == store.KindPDF && !download)
	disp := "attachment"
	if inline {
		disp = "inline"
	}
	if cd := mime.FormatMediaType(disp, map[string]string{"filename": filename}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	}
	w.Header().Set("Content-Type", media)
	if n.Kind == store.KindPDF || inline {
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'")
	}
	if info.Encoding != "" {
		raw, err := io.ReadAll(f)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "read content failed")
			return
		}
		decoded, err := store.DecodeContent(info, raw)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "decode content failed")
			return
		}
		http.ServeContent(w, r, filename, n.UpdatedAt, bytes.NewReader(decoded))
		return
	}
	http.ServeContent(w, r, filename, n.UpdatedAt, f)
}

func safeFilename(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return "mindstore"
	}
	var b strings.Builder
	for _, r := range v {
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' || r < 0x20:
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
		if b.Len() > 120 {
			break
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "mindstore"
	}
	return out
}

func extensionForMedia(media string) string {
	base := strings.TrimSpace(strings.Split(media, ";")[0])
	switch base {
	case "application/pdf":
		return ".pdf"
	case "text/markdown":
		return ".md"
	case "application/msword":
		return ".doc"
	case "application/vnd.openxmlformats-officedocument.wordprocessingml.document":
		return ".docx"
	case "application/vnd.ms-excel":
		return ".xls"
	case "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
		return ".xlsx"
	case "application/vnd.oasis.opendocument.text":
		return ".odt"
	case "application/vnd.oasis.opendocument.spreadsheet":
		return ".ods"
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/svg+xml":
		return ".svg"
	case "text/plain":
		return ".txt"
	}
	if exts, _ := mime.ExtensionsByType(base); len(exts) > 0 {
		return exts[0]
	}
	return ""
}

func (s *Server) handleNodeFaviconGet(w http.ResponseWriter, r *http.Request) {
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid node id")
		return
	}
	n, ok := img.Nodes[id]
	if !ok || !s.canViewNode(space, img, id, s.session(r)) {
		writeErr(w, http.StatusNotFound, "node not found")
		return
	}
	if n.Bookmark == nil || n.Bookmark.Favicon.IsZero() {
		writeErr(w, http.StatusNotFound, "favicon not available")
		return
	}
	f, err := s.fs.Open(n.Bookmark.Favicon)
	if err != nil {
		writeErr(w, http.StatusNotFound, "favicon missing")
		return
	}
	defer f.Close()
	media := ""
	if _, mt, err := s.st.BlobMeta(r.Context(), n.Bookmark.Favicon); err == nil {
		media = mt
	}
	if media == "" {
		media = "image/x-icon"
	}
	w.Header().Set("Content-Type", media)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("Content-Disposition", "inline")
	if strings.Contains(media, "svg") {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	}
	http.ServeContent(w, r, "favicon", n.UpdatedAt, f)
}

func (s *Server) handleNodeFaviconUpload(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid node id")
		return
	}
	existing, ok := img.Nodes[id]
	if !ok || !s.canViewNode(space, img, id, sess) {
		writeErr(w, http.StatusNotFound, "node not found")
		return
	}
	if _, _, ok := s.requireNodeLevel(w, space, img, id, sess, store.PermModify); !ok {
		return
	}
	if existing.Bookmark == nil || existing.Bookmark.URL == "" {
		writeErr(w, http.StatusBadRequest, "node is not a bookmark")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var data []byte
	var hint string
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		if err := r.ParseMultipartForm(512 << 10); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid multipart body")
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		f, hdr, err := r.FormFile("favicon")
		if err != nil {
			f, hdr, err = r.FormFile("file")
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, "missing favicon file")
			return
		}
		defer f.Close()
		data, err = io.ReadAll(io.LimitReader(f, 600<<10))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "read favicon failed")
			return
		}
		hint = hdr.Header.Get("Content-Type")
		if hint == "" || hint == "application/octet-stream" {
			hint = mime.TypeByExtension(filepath.Ext(hdr.Filename))
		}
	} else {
		data, err = io.ReadAll(io.LimitReader(r.Body, 600<<10))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "read favicon failed")
			return
		}
		hint = r.Header.Get("Content-Type")
	}
	media, err := enrich.ValidateFavicon(data, hint)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	sum, _, err := s.fs.PutBytes(data)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store favicon failed")
		return
	}
	bm := *existing.Bookmark
	bm.Favicon = sum
	bm.CheckedAt = time.Now().UTC()
	op := &store.Op{
		Type: store.OpUpdateNode, Space: space, NodeID: id, Actor: sess.Email,
		ActorAdmin:  sess.Admin(s.cfg.OIDCAdminGroup),
		SetBookmark: true, Bookmark: &bm, FaviconMedia: media,
	}
	if err := s.st.Do(r.Context(), op); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, op.ResultNode)
}

func (s *Server) handleNodeFaviconFetch(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("node"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid node id")
		return
	}
	n, ok := img.Nodes[id]
	if !ok || !s.canViewNode(space, img, id, sess) {
		writeErr(w, http.StatusNotFound, "node not found")
		return
	}
	if _, _, ok := s.requireNodeLevel(w, space, img, id, sess, store.PermModify); !ok {
		return
	}
	if n.Bookmark == nil || n.Bookmark.URL == "" {
		writeErr(w, http.StatusBadRequest, "node is not a bookmark")
		return
	}
	if s.enrich == nil {
		writeErr(w, http.StatusServiceUnavailable, "enrichment unavailable")
		return
	}
	if !s.allowBucket(&s.favFetch, sess.Email+"/"+id.String(), 3, 0.2) {
		writeErr(w, http.StatusTooManyRequests, "favicon fetch rate limit")
		return
	}
	updated, err := s.enrich.EnrichBookmark(r.Context(), space, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeErr(w, http.StatusBadGateway, "favicon fetch failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handlePresence(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, _, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	var p realtime.Presence
	if !decodeJSON(w, r, &p) {
		return
	}
	if len(p.View) > 64 || len(p.Selection) > 64 || len(p.Reaction) > 32 {
		writeErr(w, http.StatusBadRequest, "presence payload too large")
		return
	}
	if !s.allowPresence(sess.Email) {
		writeErr(w, http.StatusTooManyRequests, "presence rate limit")
		return
	}
	user := realtime.User{Email: sess.Email, Name: sess.Name, Admin: sess.Admin(s.cfg.OIDCAdminGroup)}
	s.hubs.Hub(space).Presence(user, p)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) allowPresence(email string) bool {
	return s.allowBucket(&s.pres, email, 10, 20)
}

func (s *Server) allowBucket(m *map[string]*rateBucket, key string, burst, refillPerSec float64) bool {
	now := time.Now()
	s.presMu.Lock()
	defer s.presMu.Unlock()
	if *m == nil {
		*m = map[string]*rateBucket{}
	}
	b := (*m)[key]
	if b == nil {
		b = &rateBucket{tokens: burst, last: now}
		(*m)[key] = b
	}
	elapsed := now.Sub(b.last).Seconds()
	b.tokens += elapsed * refillPerSec
	if b.tokens > burst {
		b.tokens = burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (s *Server) handleLeavePresence(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireWrite(w, r)
	if !ok {
		return
	}
	space, _, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	user := realtime.User{Email: sess.Email, Name: sess.Name, Admin: sess.Admin(s.cfg.OIDCAdminGroup)}
	s.hubs.Hub(space).Leave(user)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAsk(w http.ResponseWriter, r *http.Request) {
	space, img, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	var req struct {
		Question string `json:"question"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Question = strings.TrimSpace(req.Question)
	if req.Question == "" || utf8.RuneCountInString(req.Question) > 2000 {
		writeErr(w, http.StatusBadRequest, "question required")
		return
	}
	if s.agent == nil || !s.agent.Configured() {
		writeErr(w, http.StatusServiceUnavailable, "agent_not_configured")
		return
	}
	spaceName := ""
	if sp, err := s.st.GetSpace(r.Context(), space); err == nil {
		spaceName = sp.Name
	}
	allowed := s.rootPerms(space, img, s.session(r))
	nodes := make([]agent.ContextNode, 0, len(img.Nodes))
	for _, n := range img.Ordered() {
		if len(nodes) >= 250 {
			break
		}
		if allowed[img.RootOf(n.ID)] < store.PermView {
			continue
		}
		cn := agent.ContextNode{ID: n.ID.String(), Title: n.Title, Subtitle: n.Subtitle, Kind: int(n.Kind)}
		if n.Bookmark != nil {
			cn.Text = n.Bookmark.URL
		}
		if n.Kind == store.KindMarkdown && !n.Content.IsZero() {
			if b, _, err := s.st.ReadContent(r.Context(), s.fs, n.Content, 1500); err == nil {
				cn.Text = string(b)
			}
		}
		nodes = append(nodes, cn)
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	enc := json.NewEncoder(w)
	err := s.agent.Ask(r.Context(), spaceName, req.Question, nodes, func(ch agent.Chunk) error {
		if err := enc.Encode(ch); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	})
	if err != nil {
		_ = enc.Encode(map[string]any{"error": err.Error()})
		if flusher != nil {
			flusher.Flush()
		}
	}
}

func (s *Server) handleAdminStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r, false); !ok {
		return
	}
	spaces, _ := s.st.ListSpaces(r.Context())
	out := make([]map[string]any, 0, len(spaces))
	for _, sp := range spaces {
		entry := map[string]any{"space": sp}
		if img := s.st.Image(sp.ID); img != nil {
			entry["node_count"] = len(img.Nodes)
			entry["root_count"] = len(img.Roots)
		}
		if items, err := s.st.ListTrash(r.Context(), sp.ID); err == nil {
			entry["trash_count"] = len(items)
		}
		out = append(out, entry)
	}
	blobs, _ := s.st.ListBlobs(r.Context())
	var storeBytes int64
	_ = filepath.WalkDir(s.fs.Root(), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				storeBytes += info.Size()
			}
		}
		return nil
	})
	var lastMaint any
	if rep := s.st.LastMaintenance(); rep != nil {
		lastMaint = rep
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":          version.Version,
		"started_at":       s.started,
		"uptime_seconds":   int(time.Since(s.started).Seconds()),
		"db_path":          s.st.Path(),
		"store_dir":        s.fs.Root(),
		"idx_dir":          s.st.IdxRoot(),
		"backup_dir":       s.cfg.DBBackupDir,
		"spaces":           out,
		"blobs":            len(blobs),
		"store_bytes":      storeBytes,
		"last_maintenance": lastMaint,
	})
}

func (s *Server) handleAdminMaintenance(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r, true); !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	rep, err := s.st.RunMaintenance(ctx, store.MaintenanceConfig{
		BackupDir: s.cfg.DBBackupDir,
		FileStore: s.fs,
		TrashTTL:  s.cfg.TrashTTL,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// aliases to keep imports local and explicit
