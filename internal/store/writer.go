package store

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	queueCapacity = 65536
	maxBatch      = 500
	batchWait     = 50 * time.Millisecond
)

type OpType int

const (
	OpFlush OpType = iota + 1
	OpCreateNode
	OpUpdateNode
	OpMoveNode
	OpDeleteNode
	OpRestoreTrash
	OpPurgeTrash
	OpCreateSpace
	OpRenameSpace
	OpIndexNode
	OpDeleteIndex
	OpResetIndex
	OpSetACL
	OpCreateList
	OpUpdateList
	OpDeleteList
)

type Op struct {
	Type             OpType
	Space            uuid.UUID
	NodeID           uuid.UUID
	Parent           uuid.UUID
	Pos              uint16
	Kind             Kind
	Title            string
	Subtitle         string
	Content          Sum
	ContentSize      int64
	ContentMediaType string
	ContentEncoding  string
	SetTitle         bool
	SetSubtitle      bool
	SetContent       bool
	SetBookmark      bool
	SetIndex         bool
	IndexText        string
	FaviconMedia     string
	Body             string
	Bookmark         *Bookmark
	Actor            string
	TrashID          uuid.UUID
	UseTargetParent  bool
	TargetParent     uuid.UUID
	TargetPos        uint16
	SpaceID          uuid.UUID
	Name             string
	ActorAdmin       bool
	ACL              []ACLEntry
	ListID           uuid.UUID
	Members          []string

	ResultNode      *Node
	ResultNodes     []*Node
	ResultSpace     *Space
	ResultTrashID   uuid.UUID
	ResultTrashItem *TrashItem
	ResultList      *UserList
	ResultCount     int
}

func (o *Op) resetResult() {
	o.ResultNode = nil
	o.ResultNodes = nil
	o.ResultSpace = nil
	o.ResultTrashID = uuid.Nil
	o.ResultTrashItem = nil
	o.ResultList = nil
	o.ResultCount = 0
}

type Future struct {
	done chan struct{}
	err  error
	once sync.Once
}

func newFuture() *Future { return &Future{done: make(chan struct{})} }

func (f *Future) resolve(err error) {
	f.once.Do(func() {
		f.err = err
		close(f.done)
	})
}

func (f *Future) Wait(ctx context.Context) error {
	select {
	case <-f.done:
		return f.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

type request struct {
	op  *Op
	fut *Future
}

type pauseReq struct {
	ack    chan struct{}
	resume chan struct{}
}

type Writer struct {
	st      *Store
	queue   chan *request
	pauseCh chan pauseReq
	done    chan struct{}

	mu        sync.RWMutex
	closed    bool
	closeOnce sync.Once
}

func newWriter(st *Store) *Writer {
	w := &Writer{
		st:      st,
		queue:   make(chan *request, queueCapacity),
		pauseCh: make(chan pauseReq),
		done:    make(chan struct{}),
	}
	go w.run()
	return w
}

func (w *Writer) Enqueue(op *Op) *Future {
	fut := newFuture()
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		fut.resolve(ErrClosed)
		return fut
	}
	w.queue <- &request{op: op, fut: fut}
	return fut
}

func (w *Writer) Flush(ctx context.Context) error {
	return w.Enqueue(&Op{Type: OpFlush}).Wait(ctx)
}

func (w *Writer) Pause(ctx context.Context) (func(), error) {
	p := pauseReq{ack: make(chan struct{}), resume: make(chan struct{})}
	select {
	case w.pauseCh <- p:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-w.done:
		return nil, ErrClosed
	}
	select {
	case <-p.ack:
		var once sync.Once
		return func() { once.Do(func() { close(p.resume) }) }, nil
	case <-ctx.Done():
		go func() {
			<-p.ack
			close(p.resume)
		}()
		return nil, ctx.Err()
	case <-w.done:
		return nil, ErrClosed
	}
}

func (w *Writer) Close() {
	w.closeOnce.Do(func() {
		w.mu.Lock()
		w.closed = true
		close(w.queue)
		w.mu.Unlock()
		<-w.done
	})
}

func (w *Writer) run() {
	defer close(w.done)
	var batch []*request
	var timer *time.Timer
	var timerC <-chan time.Time
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerC = nil
		}
	}
	flush := func() {
		stopTimer()
		if len(batch) == 0 {
			return
		}
		w.flush(batch)
		batch = nil
	}
	for {
		var ch <-chan *request
		if batch == nil {
			ch = w.queue
		} else {
			ch = w.queue
		}
		select {
		case req, ok := <-ch:
			if !ok {
				flush()
				return
			}
			if batch == nil {
				batch = []*request{req}
				timer = time.NewTimer(batchWait)
				timerC = timer.C
			} else {
				batch = append(batch, req)
				if len(batch) >= maxBatch {
					flush()
				}
			}
		case <-timerC:
			flush()
		case p := <-w.pauseCh:
			flush()
			close(p.ack)
			<-p.resume
		}
	}
}

func (w *Writer) flush(batch []*request) {
	intents := make([]*Op, len(batch))
	for i, r := range batch {
		intents[i] = r.op
	}
	changes, err := w.applyBatch(intents)
	if err == nil {
		affected := affectedSpaces(intents, changes)
		rerr := w.reloadAll(affected, intents)
		if rerr != nil {
			slog.Error("store: reload image after commit failed", "error", rerr)
			for _, r := range batch {
				r.fut.resolve(rerr)
			}
			return
		}
		publishChanges(w.st, intents, changes)
		for _, r := range batch {
			r.fut.resolve(nil)
		}
		return
	}
	// Batch rolled back as a whole; replay each op in its own transaction so
	// one invalid operation fails alone with its own error.
	for _, r := range batch {
		opChanges, opErr := w.applyBatch([]*Op{r.op})
		if opErr == nil {
			affected := affectedSpaces([]*Op{r.op}, opChanges)
			ops := []*Op{r.op}
			if rerr := w.reloadAll(affected, ops); rerr != nil {
				slog.Error("store: reload image after replay failed", "error", rerr)
				opErr = rerr
			} else {
				publishChanges(w.st, ops, opChanges)
			}
		}
		r.fut.resolve(opErr)
	}
}

type idxMutation struct {
	id   uuid.UUID
	text string
}

func idxMutations(ops []*Op) []idxMutation {
	var out []idxMutation
	for _, op := range ops {
		switch op.Type {
		case OpCreateNode:
			if op.ResultNode != nil && op.ResultNode.HasIndex {
				out = append(out, idxMutation{id: op.ResultNode.ID, text: op.IndexText})
			}
		case OpUpdateNode:
			if op.SetIndex && op.ResultNode != nil {
				out = append(out, idxMutation{id: op.ResultNode.ID, text: op.IndexText})
			}
		}
	}
	return out
}

func (w *Writer) applyBatch(ops []*Op) ([]Change, error) {
	tx, err := w.st.writerDB.Begin()
	if err != nil {
		return nil, err
	}
	var all []Change
	for _, op := range ops {
		op.resetResult()
		ch, err := applyOp(tx, op, time.Now().UTC())
		if err != nil {
			_ = tx.Rollback()
			return nil, err
		}
		all = append(all, ch...)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for _, m := range idxMutations(ops) {
		if err := w.st.writeIndexText(m.id, m.text); err != nil {
			slog.Error("store: write index text failed", "node", m.id, "error", err)
		}
	}
	return all, nil
}

func (w *Writer) reloadAll(spaces map[uuid.UUID]bool, ops []*Op) error {
	if hasListOp(ops) {
		if err := w.st.reloadLists(); err != nil {
			return err
		}
	}
	for sp := range spaces {
		if err := w.st.reloadSpace(sp); err != nil {
			return err
		}
	}
	return nil
}

func hasListOp(ops []*Op) bool {
	for _, op := range ops {
		switch op.Type {
		case OpCreateList, OpUpdateList, OpDeleteList:
			return true
		}
	}
	return false
}

func isIndexOp(t OpType) bool {
	return t == OpIndexNode || t == OpDeleteIndex || t == OpResetIndex
}

func affectedSpaces(ops []*Op, changes []Change) map[uuid.UUID]bool {
	out := map[uuid.UUID]bool{}
	for _, op := range ops {
		if isIndexOp(op.Type) {
			continue
		}
		if op.Space != uuid.Nil {
			out[op.Space] = true
		}
		if op.SpaceID != uuid.Nil {
			out[op.SpaceID] = true
		}
		if op.ResultSpace != nil {
			out[op.ResultSpace.ID] = true
		}
		for _, ch := range changes {
			if ch.Node != nil {
				out[ch.Node.Space] = true
			}
			for _, n := range ch.Nodes {
				if n != nil {
					out[n.Space] = true
				}
			}
			if ch.Space != nil {
				out[ch.Space.ID] = true
			}
			if ch.SpaceID != uuid.Nil {
				out[ch.SpaceID] = true
			}
		}
	}
	return out
}

func publishChanges(st *Store, ops []*Op, changes []Change) {
	bySpace := map[uuid.UUID][]Change{}
	for _, ch := range changes {
		sp := uuid.Nil
		switch {
		case ch.Node != nil:
			sp = ch.Node.Space
		case ch.Space != nil:
			sp = ch.Space.ID
		case len(ch.Nodes) > 0 && ch.Nodes[0] != nil:
			sp = ch.Nodes[0].Space
		case ch.SpaceID != uuid.Nil:
			sp = ch.SpaceID
		}
		if sp == uuid.Nil {
			for _, op := range ops {
				if op.Space != uuid.Nil {
					sp = op.Space
					break
				}
			}
		}
		if sp != uuid.Nil {
			bySpace[sp] = append(bySpace[sp], ch)
		}
	}
	for sp, list := range bySpace {
		st.publish(sp, list)
	}
}

func nodeChangesOfType(typ string, nodes ...*Node) []Change {
	var out []Change
	for _, n := range nodes {
		if n != nil {
			out = append(out, Change{Type: typ, Node: n})
		}
	}
	return out
}
