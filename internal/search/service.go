// Package search maintains the SQLite FTS5 index over all nodes.
package search

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"paepcke.de/mindstore/internal/filestore"
	"paepcke.de/mindstore/internal/store"
)

type Service struct {
	st      *store.Store
	fs      *filestore.Store
	logger  *slog.Logger
	tasks   chan task
	pending atomic.Int64
	dirty   atomic.Bool
	done    chan struct{}
}

type task struct {
	space  uuid.UUID
	nodeID uuid.UUID
	delete bool
}

func New(st *store.Store, fs *filestore.Store, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		st: st, fs: fs, logger: logger,
		tasks: make(chan task, 65536),
		done:  make(chan struct{}),
	}
}

// Start performs a full rebuild and then follows committed store changes.
func (s *Service) Start(ctx context.Context) error {
	s.st.AddChangeListener(s.onChanges)
	if err := s.Rebuild(ctx); err != nil {
		return err
	}
	go s.run(ctx)
	return nil
}

func (s *Service) Done() <-chan struct{} { return s.done }

func (s *Service) onChanges(space uuid.UUID, changes []store.Change) {
	for _, ch := range changes {
		switch ch.Type {
		case "node.upsert":
			if ch.Node != nil {
				s.enqueue(task{space: space, nodeID: ch.Node.ID})
			}
		case "node.delete":
			ids := ch.DeletedIDs
			if len(ids) == 0 {
				ids = []uuid.UUID{ch.NodeID}
			}
			for _, id := range ids {
				s.enqueue(task{space: space, nodeID: id, delete: true})
			}
		}
	}
}

func (s *Service) enqueue(t task) {
	s.pending.Add(1)
	select {
	case s.tasks <- t:
	default:
		s.pending.Add(-1)
		s.dirty.Store(true)
		s.logger.Warn("search: task queue full, scheduling resync")
	}
}

// WaitIdle blocks until queued index tasks have been applied or ctx expires.
func (s *Service) WaitIdle(ctx context.Context, max time.Duration) error {
	if max <= 0 {
		max = 2 * time.Second
	}
	deadline := time.NewTimer(max)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for {
		if s.pending.Load() == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("search index busy")
		case <-tick.C:
		}
	}
}

func (s *Service) run(ctx context.Context) {
	defer close(s.done)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-s.tasks:
			batch := []task{t}
		drain:
			for len(batch) < 250 {
				select {
				case next := <-s.tasks:
					batch = append(batch, next)
				default:
					break drain
				}
			}
			s.apply(ctx, batch)
			s.pending.Add(-int64(len(batch)))
		case <-ticker.C:
			if s.dirty.Swap(false) {
				if err := s.Rebuild(ctx); err != nil {
					s.dirty.Store(true)
					s.logger.Error("search: resync failed", "error", err)
				}
			}
		}
	}
}

func (s *Service) apply(ctx context.Context, batch []task) {
	var futs []*store.Future
	for _, t := range batch {
		op := s.buildOp(ctx, t)
		if op == nil {
			continue
		}
		futs = append(futs, s.st.Enqueue(op))
	}
	for _, f := range futs {
		if err := f.Wait(ctx); err != nil && ctx.Err() == nil {
			s.logger.Warn("search: index update failed", "error", err)
		}
	}
}

func (s *Service) buildOp(ctx context.Context, t task) *store.Op {
	if t.delete || s.st.Image(t.space) == nil {
		if t.nodeID == uuid.Nil {
			return nil
		}
		return &store.Op{Type: store.OpDeleteIndex, Space: t.space, NodeID: t.nodeID}
	}
	n, ok := s.st.Image(t.space).Node(t.nodeID)
	if !ok {
		return &store.Op{Type: store.OpDeleteIndex, Space: t.space, NodeID: t.nodeID}
	}
	body := ""
	if n.Kind == store.KindMarkdown && !n.Content.IsZero() && s.fs != nil {
		if b, _, err := s.st.ReadContent(ctx, s.fs, n.Content, 4<<20); err == nil {
			body = string(b)
		}
	} else if n.Bookmark != nil {
		body = n.Bookmark.URL
	}
	indexText := s.st.IndexText(n)
	if utf8.RuneCountInString(indexText) > 2<<20 {
		indexText = string([]rune(indexText)[:2<<20])
	}
	op := &store.Op{
		Type: store.OpIndexNode, Space: t.space, NodeID: n.ID,
		Title: n.Title, Subtitle: n.Subtitle, Body: body, IndexText: indexText,
	}
	_ = ctx
	return op
}

// Rebuild clears and repopulates the FTS5 index from the RAM image and file store.
func (s *Service) Rebuild(ctx context.Context) error {
	start := time.Now()
	if err := s.st.ResetSearchIndex(ctx); err != nil {
		return err
	}
	spaces, err := s.st.ListSpaces(ctx)
	if err != nil {
		return err
	}
	total := 0
	var futs []*store.Future
	flush := func() error {
		for _, f := range futs {
			if err := f.Wait(ctx); err != nil {
				return err
			}
		}
		futs = futs[:0]
		return nil
	}
	for _, sp := range spaces {
		img := s.st.Image(sp.ID)
		if img == nil {
			continue
		}
		for _, n := range img.Ordered() {
			op := s.buildOp(ctx, task{space: sp.ID, nodeID: n.ID})
			if op == nil {
				continue
			}
			futs = append(futs, s.st.Enqueue(op))
			total++
			if len(futs) >= 500 {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}
	s.logger.Info("search: fts5 index rebuilt", "nodes", total, "duration_ms", time.Since(start).Milliseconds())
	return nil
}

// QueryTerms returns normalized search terms for highlighting.
func QueryTerms(q string) []string {
	fields := strings.Fields(strings.ToLower(q))
	var out []string
	for _, f := range fields {
		f = strings.Trim(f, ".,;:!?()[]{}\"'`")
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}
