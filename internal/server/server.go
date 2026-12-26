package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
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
	"paepcke.de/mindstore/internal/version"
	"paepcke.de/mindstore/internal/webui"
)

const maxJSONBody = 2 << 20
const maxUploadBody = 128 << 20

type Server struct {
	cfg     *config.Config
	st      *store.Store
	fs      *filestore.Store
	auth    *auth.Auth
	hubs    *realtime.Manager
	agent   *agent.Client
	search  *search.Service
	enrich  *enrich.Service
	ocr     *ocr.Engine
	checkin *checkin.Processor
	logger  *slog.Logger
	started time.Time
	webFS   fs.FS
	index   []byte
	mux     *http.ServeMux

	presMu   sync.Mutex
	pres     map[string]*rateBucket
	favFetch map[string]*rateBucket
}

type rateBucket struct {
	tokens float64
	last   time.Time
}

func New(cfg *config.Config, st *store.Store, fst *filestore.Store, a *auth.Auth, hubs *realtime.Manager, ag *agent.Client, idx *search.Service, enr *enrich.Service, ocrEngine *ocr.Engine, logger *slog.Logger) (*Server, error) {
	if cfg == nil || st == nil || fst == nil || a == nil || hubs == nil || logger == nil {
		return nil, errors.New("server: missing dependency")
	}
	sub, err := fs.Sub(webui.FS, "static")
	if err != nil {
		return nil, err
	}
	index, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		return nil, fmt.Errorf("webui index: %w", err)
	}
	s := &Server{
		cfg: cfg, st: st, fs: fst, auth: a, hubs: hubs, agent: ag, search: idx, enrich: enr, ocr: ocrEngine,
		checkin: checkin.New(ocrEngine), logger: logger,
		started: time.Now(), webFS: sub, index: index, pres: map[string]*rateBucket{}, favFetch: map[string]*rateBucket{},
	}
	hubs.SetRootFilter(func(space uuid.UUID, user *realtime.User, root uuid.UUID) bool {
		actor := ""
		admin := false
		if user != nil {
			actor = user.Email
			admin = user.Admin
		}
		return st.RootPermission(space, root, actor, admin) >= store.PermView
	})
	s.mux = http.NewServeMux()
	s.routes()
	return s, nil
}

func (s *Server) Handler() http.Handler {
	return s.withSecurity(s.withRecover(s.mux))
}

func (s *Server) routes() {
	m := s.mux
	m.HandleFunc("GET /healthz", s.handleHealth)
	m.HandleFunc("GET /api/v1/config", s.handleConfig)
	m.HandleFunc("GET /api/auth/me", s.handleMe)
	m.HandleFunc("GET /api/auth/login", s.auth.LoginStart)
	m.HandleFunc("GET /api/auth/callback", s.auth.Callback)
	m.HandleFunc("POST /api/auth/logout", s.handleLogout)

	m.HandleFunc("GET /api/v1/spaces", s.handleListSpaces)
	m.HandleFunc("POST /api/v1/spaces", s.handleCreateSpace)
	m.HandleFunc("PATCH /api/v1/spaces/{space}", s.handleRenameSpace)

	m.HandleFunc("GET /api/v1/lists", s.handleListLists)
	m.HandleFunc("GET /api/v1/lists/{list}", s.handleGetList)
	m.HandleFunc("POST /api/v1/lists", s.handleCreateList)
	m.HandleFunc("PATCH /api/v1/lists/{list}", s.handleUpdateList)
	m.HandleFunc("DELETE /api/v1/lists/{list}", s.handleDeleteList)

	m.HandleFunc("GET /api/v1/s/{space}", s.handleSnapshot)
	m.HandleFunc("GET /api/v1/s/{space}/events", s.handleEvents)
	m.HandleFunc("GET /api/v1/s/{space}/search", s.handleSearch)
	m.HandleFunc("GET /api/v1/s/{space}/nodes/{node}", s.handleGetNode)
	m.HandleFunc("GET /api/v1/s/{space}/nodes/{node}/content", s.handleContent)
	m.HandleFunc("GET /api/v1/s/{space}/nodes/{node}/favicon", s.handleNodeFaviconGet)
	m.HandleFunc("POST /api/v1/s/{space}/nodes/{node}/favicon", s.handleNodeFaviconUpload)
	m.HandleFunc("POST /api/v1/s/{space}/nodes/{node}/favicon/fetch", s.handleNodeFaviconFetch)
	m.HandleFunc("POST /api/v1/s/{space}/nodes", s.handleCreateNode)
	m.HandleFunc("PATCH /api/v1/s/{space}/nodes/{node}", s.handleUpdateNode)
	m.HandleFunc("PUT /api/v1/s/{space}/nodes/{node}/content", s.handlePutContent)
	m.HandleFunc("POST /api/v1/s/{space}/nodes/{node}/move", s.handleMoveNode)
	m.HandleFunc("DELETE /api/v1/s/{space}/nodes/{node}", s.handleDeleteNode)
	m.HandleFunc("GET /api/v1/s/{space}/nodes/{node}/acl", s.handleGetACL)
	m.HandleFunc("PUT /api/v1/s/{space}/nodes/{node}/acl", s.handlePutACL)
	m.HandleFunc("POST /api/v1/s/{space}/upload", s.handleUpload)
	m.HandleFunc("GET /api/v1/s/{space}/trash", s.handleListTrash)
	m.HandleFunc("DELETE /api/v1/s/{space}/trash", s.handleEmptyTrash)
	m.HandleFunc("POST /api/v1/s/{space}/trash/{trash}/restore", s.handleRestoreTrash)
	m.HandleFunc("DELETE /api/v1/s/{space}/trash/{trash}", s.handlePurgeTrash)
	m.HandleFunc("POST /api/v1/s/{space}/presence", s.handlePresence)
	m.HandleFunc("DELETE /api/v1/s/{space}/presence", s.handleLeavePresence)
	m.HandleFunc("POST /api/v1/s/{space}/ask", s.handleAsk)

	m.HandleFunc("GET /api/v1/admin/status", s.handleAdminStatus)
	m.HandleFunc("POST /api/v1/admin/maintenance", s.handleAdminMaintenance)

	m.Handle("GET /assets/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".woff2") {
			w.Header().Set("Content-Type", "font/woff2")
			w.Header().Set("Cache-Control", "public, max-age=86400")
		}
		http.FileServer(http.FS(s.webFS)).ServeHTTP(w, r)
	}))
	m.HandleFunc("GET /favicon.ico", s.handleFavicon)
	m.HandleFunc("GET /", s.handleIndex)
	m.HandleFunc("GET /s/{space}", s.handleIndex)
	m.HandleFunc("GET /s/{space}/n/{node}", s.handleIndex)
}

func (s *Server) withSecurity(next http.Handler) http.Handler {
	imgSources := "'self' data: blob:"
	seenOrigins := map[string]bool{}
	for _, raw := range []string{s.cfg.BrandLogoURL, s.cfg.BrandLogoDarkURL} {
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u.Scheme != "" && u.Host != "" {
			origin := u.Scheme + "://" + u.Host
			if !seenOrigins[origin] {
				seenOrigins[origin] = true
				imgSources += " " + origin
			}
		}
	}
	csp := "default-src 'self'; script-src 'self'; style-src 'self'; img-src " + imgSources + "; font-src 'self'; connect-src 'self'; frame-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Permissions-Policy", "geolocation=(), microphone=(), camera=()")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				s.logger.Error("panic in handler", "path", r.URL.Path, "panic", v)
				writeErr(w, http.StatusInternalServerError, "internal server error")
			}
		}()
		start := time.Now()
		next.ServeHTTP(w, r)
		if s.cfg.Debug {
			s.logger.Debug("request", "method", r.Method, "path", r.URL.Path, "dur_ms", time.Since(start).Milliseconds())
		}
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func storeErrStatus(err error) int {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, store.ErrValidation):
		return http.StatusBadRequest
	case errors.Is(err, store.ErrLimit), errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrCycle):
		return http.StatusConflict
	case errors.Is(err, store.ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, store.ErrClosed):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func writeStoreErr(w http.ResponseWriter, err error) {
	writeErr(w, storeErrStatus(err), err.Error())
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBody)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func parseUUID(v string) (uuid.UUID, error) {
	if v == "" {
		return uuid.Nil, nil
	}
	return uuid.Parse(v)
}

func (s *Server) session(r *http.Request) *auth.Session {
	sess, _ := s.auth.Session(r)
	return sess
}

func (s *Server) requireWrite(w http.ResponseWriter, r *http.Request) (*auth.Session, bool) {
	sess := s.session(r)
	if sess == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "login_required", "message": "Anmeldung erforderlich."})
		return nil, false
	}
	if !checkCSRF(r) {
		writeErr(w, http.StatusForbidden, "csrf check failed")
		return nil, false
	}
	return sess, true
}

func checkCSRF(r *http.Request) bool {
	if r.Header.Get("X-Mindstore-CSRF") != "1" {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !sameHost(u.Host, r.Host) {
			return false
		}
		return true
	}
	if ref := r.Header.Get("Referer"); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || !sameHost(u.Host, r.Host) {
			return false
		}
	}
	return true
}

func sameHost(a, b string) bool {
	a = strings.ToLower(a)
	b = strings.ToLower(b)
	if a == b {
		return true
	}
	if strings.HasPrefix(b, "www.") {
		return a == strings.TrimPrefix(b, "www.")
	}
	return false
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request, write bool) (*auth.Session, bool) {
	sess := s.session(r)
	if sess == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "login_required", "message": "Anmeldung erforderlich."})
		return nil, false
	}
	if !sess.Admin(s.cfg.OIDCAdminGroup) {
		writeErr(w, http.StatusForbidden, "admin rights required")
		return nil, false
	}
	if write && !checkCSRF(r) {
		writeErr(w, http.StatusForbidden, "csrf check failed")
		return nil, false
	}
	return sess, true
}

func (s *Server) spaceImage(w http.ResponseWriter, r *http.Request) (uuid.UUID, *store.Image, bool) {
	space, err := uuid.Parse(r.PathValue("space"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid space id")
		return uuid.Nil, nil, false
	}
	img := s.st.Image(space)
	if img == nil {
		writeErr(w, http.StatusNotFound, "space not found")
		return uuid.Nil, nil, false
	}
	return space, img, true
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": version.Version})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	sess := s.session(r)
	agentEnabled := s.agent != nil && s.agent.Configured()
	writeJSON(w, http.StatusOK, map[string]any{
		"version": version.Version,
		"brand": map[string]string{
			"name":          s.cfg.BrandName,
			"company":       s.cfg.BrandCompanyName,
			"logo_url":      s.cfg.BrandLogoURL,
			"logo_dark_url": s.cfg.BrandLogoDarkURL,
			"vendor_url":    s.cfg.BrandVendorURL,
		},
		"login": map[string]any{
			"line1":           s.cfg.LoginLine1,
			"line2":           s.cfg.LoginLine2,
			"line3":           s.cfg.LoginLine3,
			"provider":        s.cfg.OIDCProviderName,
			"login_available": s.auth.Configured(),
		},
		"agent_enabled": agentEnabled,
		"ocr": map[string]any{
			"llm_configured": s.cfg.OCRConfigured(),
			"engines":        s.ocr.Status(),
		},
		"default_space": store.DefaultSpaceID,
		"repo":          s.cfg.Repo,
		"auth":          s.auth.Me(sess),
	})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.auth.Me(s.session(r)))
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	sess := s.session(r)
	if sess != nil {
		if !checkCSRF(r) {
			writeErr(w, http.StatusForbidden, "csrf check failed")
			return
		}
		s.hubs.LeaveAll(realtime.User{Email: sess.Email, Name: sess.Name, Admin: sess.Admin(s.cfg.OIDCAdminGroup)})
	}
	s.auth.Logout(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	b, err := fs.ReadFile(s.webFS, "assets/favicon.svg")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(b)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(s.index)
}
