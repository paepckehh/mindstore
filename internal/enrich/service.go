package enrich

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"paepcke.de/mindstore/internal/filestore"
	"paepcke.de/mindstore/internal/store"
)

type Service struct {
	st      *store.Store
	fs      *filestore.Store
	fetcher *Fetcher
	logger  *slog.Logger
	done    chan struct{}

	queueMu sync.Mutex
	queue   []task
	wake    chan struct{}

	seenMu sync.Mutex
	seen   map[uuid.UUID]string
}

type task struct {
	space  uuid.UUID
	nodeID uuid.UUID
}

func New(st *store.Store, fs *filestore.Store, logger *slog.Logger, allowPrivate bool) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		st: st, fs: fs, fetcher: NewFetcher(allowPrivate), logger: logger,
		done: make(chan struct{}), wake: make(chan struct{}, 1), seen: map[uuid.UUID]string{},
	}
}

func (s *Service) Start(ctx context.Context) {
	s.st.AddChangeListener(s.onChanges)
	s.seed(ctx)
	go s.run(ctx)
}

func (s *Service) Done() <-chan struct{} { return s.done }

func (s *Service) seed(ctx context.Context) {
	spaces, err := s.st.ListSpaces(ctx)
	if err != nil {
		return
	}
	for _, sp := range spaces {
		img := s.st.Image(sp.ID)
		if img == nil {
			continue
		}
		for _, n := range img.Ordered() {
			if n.Kind == store.KindBookmark && n.Bookmark != nil && n.Bookmark.URL != "" && n.Bookmark.Favicon.IsZero() && s.st.IndexText(n) == "" {
				s.track(n)
				s.enqueue(task{space: sp.ID, nodeID: n.ID})
			}
		}
	}
}

func (s *Service) track(n *store.Node) bool {
	url := ""
	if n != nil && n.Bookmark != nil {
		url = strings.TrimSpace(n.Bookmark.URL)
	}
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	if url == "" || s.seen[n.ID] == url {
		return false
	}
	s.seen[n.ID] = url
	return true
}

func (s *Service) onChanges(space uuid.UUID, changes []store.Change) {
	for _, ch := range changes {
		if ch.Type != "node.upsert" || ch.Node == nil {
			continue
		}
		n := ch.Node
		if n.Kind != store.KindBookmark || n.Bookmark == nil || strings.TrimSpace(n.Bookmark.URL) == "" {
			continue
		}
		if !s.track(n) {
			continue
		}
		s.enqueue(task{space: space, nodeID: n.ID})
	}
}

func (s *Service) enqueue(t task) {
	s.queueMu.Lock()
	s.queue = append(s.queue, t)
	s.queueMu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) next(ctx context.Context) (task, bool) {
	for {
		select {
		case <-ctx.Done():
			return task{}, false
		default:
		}
		s.queueMu.Lock()
		if len(s.queue) > 0 {
			t := s.queue[0]
			s.queue[0] = task{}
			s.queue = s.queue[1:]
			if len(s.queue) == 0 {
				s.queue = nil
			}
			s.queueMu.Unlock()
			return t, true
		}
		s.queueMu.Unlock()
		select {
		case <-ctx.Done():
			return task{}, false
		case <-s.wake:
		}
	}
}

func (s *Service) run(ctx context.Context) {
	defer close(s.done)
	for {
		t, ok := s.next(ctx)
		if !ok {
			return
		}
		fctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		if _, err := s.EnrichBookmark(fctx, t.space, t.nodeID); err != nil && ctx.Err() == nil {
			s.logger.Debug("enrich: bookmark failed", "node", t.nodeID, "error", err)
		}
		cancel()
	}
}

// EnrichBookmark fetches favicon and page metadata for one bookmark node.
func (s *Service) EnrichBookmark(ctx context.Context, space, nodeID uuid.UUID) (*store.Node, error) {
	img := s.st.Image(space)
	if img == nil {
		return nil, store.ErrNotFound
	}
	n, ok := img.Node(nodeID)
	if !ok {
		return nil, store.ErrNotFound
	}
	if n.Bookmark == nil || strings.TrimSpace(n.Bookmark.URL) == "" {
		return nil, errors.New("node is not a bookmark")
	}
	s.track(n)
	fctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	fav, err := s.fetcher.FetchFavicon(fctx, strings.TrimSpace(n.Bookmark.URL))
	if err != nil {
		return nil, err
	}
	fctx2, cancelCrawl := context.WithTimeout(ctx, 20*time.Second)
	crawl := s.fetcher.CrawlSite(fctx2, strings.TrimSpace(n.Bookmark.URL), fav.Page)
	cancelCrawl()
	sum, _, err := s.fs.PutBytes(fav.Data)
	if err != nil {
		return nil, err
	}
	bm := *n.Bookmark
	bm.Favicon = sum
	bm.CheckedAt = time.Now().UTC()
	op := &store.Op{
		Type: store.OpUpdateNode, Space: space, NodeID: nodeID, Actor: "system",
		SetBookmark: true, Bookmark: &bm, FaviconMedia: fav.Media,
	}
	if site := SiteIndexText(fav.Page, n.Bookmark.URL, crawl); site != "" {
		op.SetIndex = true
		op.IndexText = site
	}
	if err := s.st.Do(ctx, op); err != nil {
		return nil, err
	}
	return op.ResultNode, nil
}

func SiteIndexText(page PageData, rawURL string, crawls ...SiteCrawl) string {
	parts := make([]string, 0, 12)
	addPage := func(prefix string, p PageData) {
		if p.Title != "" {
			parts = append(parts, prefix+" title: "+p.Title)
		}
		if p.Description != "" {
			parts = append(parts, prefix+" description: "+p.Description)
		}
		if p.Keywords != "" {
			parts = append(parts, prefix+" keywords: "+p.Keywords)
		}
		if len(p.Headings) > 0 {
			parts = append(parts, prefix+" headings: "+strings.Join(p.Headings, " | "))
		}
	}
	addPage("site", page)
	if rawURL != "" {
		parts = append(parts, "url: "+rawURL)
	}
	for _, c := range crawls {
		if c.LLMsTxt != "" {
			parts = append(parts, "llms.txt:\n"+c.LLMsTxt)
		}
		if len(c.SitemapURLs) > 0 {
			limit := min(len(c.SitemapURLs), 20)
			parts = append(parts, "sitemap:\n"+strings.Join(c.SitemapURLs[:limit], "\n"))
		}
		for _, p := range c.Pages {
			addPage("page", p)
		}
	}
	text := strings.Join(parts, "\n")
	return limitRunes(text, 32<<10)
}
