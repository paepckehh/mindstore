package server

import (
	"net/http"
	"strconv"
	"time"

	"paepcke.de/mindstore/internal/realtime"
)

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	space, _, ok := s.spaceImage(w, r)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	hub := s.hubs.Hub(space)
	var since uint64
	raw := r.URL.Query().Get("since")
	if raw == "" {
		raw = r.Header.Get("Last-Event-ID")
	}
	if raw != "" {
		if v, err := strconv.ParseUint(raw, 10, 64); err == nil {
			since = v
		}
	}
	var userPtr *realtime.User
	if sess := s.session(r); sess != nil {
		u := realtime.User{Email: sess.Email, Name: sess.Name, Admin: sess.Admin(s.cfg.OIDCAdminGroup)}
		userPtr = &u
	}
	sub := hub.Subscribe(since, userPtr)
	defer sub.Close()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	for _, frame := range sub.Initial {
		if _, err := w.Write(frame); err != nil {
			return
		}
	}
	flusher.Flush()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case frame, ok := <-sub.C:
			if !ok {
				return
			}
			if _, err := w.Write(frame); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
