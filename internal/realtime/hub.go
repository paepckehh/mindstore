package realtime

import (
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

const RingSize = 1024

type Event struct {
	Seq  uint64          `json:"seq"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
	TS   int64           `json:"ts"`
}

type User struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
	Admin bool   `json:"admin,omitempty"`
}

type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type Presence struct {
	View      string `json:"view,omitempty"`
	Selection string `json:"selection,omitempty"`
	Cursor    *Point `json:"cursor,omitempty"`
	Laser     *Point `json:"laser,omitempty"`
	Reaction  string `json:"reaction,omitempty"`
}

type onlineEntry struct {
	User     User
	Presence Presence
	LastSeen time.Time
}

type Subscription struct {
	Initial [][]byte
	C       <-chan []byte
	cancel  func()
}

func (s *Subscription) Close() {
	if s.cancel != nil {
		s.cancel()
	}
}

type subscriber struct {
	ch     chan []byte
	authed bool
	user   User
}

type publishReq struct {
	typ  string
	data json.RawMessage
	root uuid.UUID
	ack  chan uint64
}

type subscribeReq struct {
	since uint64
	user  *User
	reply chan *subReply
}

type subReply struct {
	sub     *subscriber
	initial [][]byte
}

type unsubReq struct{ sub *subscriber }

type presenceReq struct {
	user User
	p    Presence
}

type leaveReq struct{ user User }

type listReq struct{ reply chan []User }

type rootFilter func(user *User, root uuid.UUID) bool

type Hub struct {
	space  uuid.UUID
	seq    atomic.Uint64
	filter atomic.Pointer[rootFilter]

	pubCh   chan publishReq
	subCh   chan subscribeReq
	unsubCh chan unsubReq
	presCh  chan presenceReq
	leaveCh chan leaveReq
	listCh  chan listReq
	stopCh  chan struct{}
	doneCh  chan struct{}
	once    sync.Once

	presenceTTL time.Duration
}

func newHub(space uuid.UUID, ttl time.Duration) *Hub {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	h := &Hub{
		space:       space,
		pubCh:       make(chan publishReq, 256),
		subCh:       make(chan subscribeReq),
		unsubCh:     make(chan unsubReq),
		presCh:      make(chan presenceReq, 256),
		leaveCh:     make(chan leaveReq),
		listCh:      make(chan listReq),
		stopCh:      make(chan struct{}),
		doneCh:      make(chan struct{}),
		presenceTTL: ttl,
	}
	go h.run()
	return h
}

func (h *Hub) Self() uuid.UUID { return h.space }

func (h *Hub) Seq() uint64 { return h.seq.Load() }

func (h *Hub) SetFilter(fn func(user *User, root uuid.UUID) bool) {
	if fn == nil {
		h.filter.Store(nil)
		return
	}
	f := rootFilter(fn)
	h.filter.Store(&f)
}

func (h *Hub) visible(user *User, root uuid.UUID) bool {
	if root == uuid.Nil {
		return true
	}
	fp := h.filter.Load()
	if fp == nil || *fp == nil {
		return true
	}
	return (*fp)(user, root)
}

func (h *Hub) publish(typ string, data any, root uuid.UUID) uint64 {
	raw, err := json.Marshal(data)
	if err != nil {
		raw = []byte("null")
	}
	ack := make(chan uint64, 1)
	select {
	case h.pubCh <- publishReq{typ: typ, data: raw, root: root, ack: ack}:
	case <-h.doneCh:
		return h.Seq()
	}
	select {
	case seq := <-ack:
		return seq
	case <-h.doneCh:
		return h.Seq()
	}
}

func (h *Hub) Publish(typ string, data any) uint64 { return h.publish(typ, data, uuid.Nil) }

func (h *Hub) PublishRoot(root uuid.UUID, typ string, data any) uint64 {
	return h.publish(typ, data, root)
}

func (h *Hub) Subscribe(since uint64, user *User) *Subscription {
	reply := make(chan *subReply, 1)
	select {
	case h.subCh <- subscribeReq{since: since, user: user, reply: reply}:
	case <-h.doneCh:
		return closedSubscription()
	}
	select {
	case r := <-reply:
		return &Subscription{Initial: r.initial, C: r.sub.ch, cancel: func() {
			select {
			case h.unsubCh <- unsubReq{sub: r.sub}:
			case <-h.doneCh:
			}
		}}
	case <-h.doneCh:
		return closedSubscription()
	}
}

func closedSubscription() *Subscription {
	ch := make(chan []byte)
	close(ch)
	return &Subscription{C: ch, cancel: func() {}}
}

func (h *Hub) Presence(user User, p Presence) {
	select {
	case h.presCh <- presenceReq{user: user, p: p}:
	case <-h.doneCh:
	}
}

func (h *Hub) Leave(user User) {
	select {
	case h.leaveCh <- leaveReq{user: user}:
	case <-h.doneCh:
	}
}

func (h *Hub) Online() []User {
	reply := make(chan []User, 1)
	select {
	case h.listCh <- listReq{reply: reply}:
	case <-h.doneCh:
		return nil
	}
	select {
	case u := <-reply:
		return u
	case <-h.doneCh:
		return nil
	}
}

func (h *Hub) Stop() {
	h.once.Do(func() {
		close(h.stopCh)
		<-h.doneCh
	})
}

func (h *Hub) run() {
	defer close(h.doneCh)
	type ringEntry struct {
		seq   uint64
		frame []byte
		root  uuid.UUID
	}
	var ring []ringEntry
	subs := map[*subscriber]bool{}
	online := map[string]*onlineEntry{}
	seq := uint64(0)

	makeEvent := func(typ string, data json.RawMessage, evSeq uint64) (Event, []byte) {
		ev := Event{Seq: evSeq, Type: typ, Data: data, TS: time.Now().UnixMilli()}
		raw, _ := json.Marshal(ev)
		frame := []byte(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", evSeq, typ, raw))
		return ev, frame
	}
	broadcast := func(frame []byte, includeAnon bool) {
		if includeAnon {
			for s := range subs {
				select {
				case s.ch <- frame:
				default:
					delete(subs, s)
					close(s.ch)
				}
			}
			return
		}
		for s := range subs {
			if !s.authed {
				continue
			}
			select {
			case s.ch <- frame:
			default:
				delete(subs, s)
				close(s.ch)
			}
		}
	}
	subscriberUser := func(s *subscriber) *User {
		if s == nil || !s.authed {
			return nil
		}
		return &s.user
	}
	broadcastEvent := func(frame []byte, root uuid.UUID) {
		for s := range subs {
			if !h.visible(subscriberUser(s), root) {
				continue
			}
			select {
			case s.ch <- frame:
			default:
				delete(subs, s)
				close(s.ch)
			}
		}
	}
	presenceFrame := func(typ string, user User, p *Presence) []byte {
		payload := map[string]any{"user": user}
		if p != nil {
			payload["presence"] = p
		}
		raw, _ := json.Marshal(payload)
		ev := Event{Seq: seq, Type: typ, Data: raw, TS: time.Now().UnixMilli()}
		body, _ := json.Marshal(ev)
		return []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", typ, body))
	}
	onlineUsers := func() []User {
		out := make([]User, 0, len(online))
		for _, e := range online {
			out = append(out, e.User)
		}
		return out
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-h.stopCh:
			for s := range subs {
				close(s.ch)
			}
			return
		case <-ticker.C:
			now := time.Now()
			for email, e := range online {
				if now.Sub(e.LastSeen) > h.presenceTTL {
					delete(online, email)
					frame := presenceFrame("presence.leave", e.User, nil)
					broadcast(frame, false)
				}
			}
		case req := <-h.pubCh:
			seq++
			_, frame := makeEvent(req.typ, req.data, seq)
			ring = append(ring, ringEntry{seq: seq, frame: frame, root: req.root})
			if len(ring) > RingSize {
				ring = ring[len(ring)-RingSize:]
			}
			h.seq.Store(seq)
			broadcastEvent(frame, req.root)
			req.ack <- seq
		case req := <-h.subCh:
			sub := &subscriber{ch: make(chan []byte, 64), authed: req.user != nil}
			if req.user != nil {
				sub.user = *req.user
			}
			subs[sub] = true
			helloData, _ := json.Marshal(map[string]any{
				"seq": seq, "you": req.user, "users": onlineUsers(),
			})
			helloEv := Event{Seq: seq, Type: "hello", Data: helloData, TS: time.Now().UnixMilli()}
			helloRaw, _ := json.Marshal(helloEv)
			initial := [][]byte{[]byte(fmt.Sprintf("event: hello\ndata: %s\n\n", helloRaw))}
			if req.since < seq {
				gap := false
				if len(ring) == 0 {
					gap = true
				} else if req.since+1 < ring[0].seq {
					gap = true
				}
				if gap {
					resetEv := Event{Seq: seq, Type: "reset", TS: time.Now().UnixMilli()}
					resetRaw, _ := json.Marshal(resetEv)
					initial = append(initial, []byte(fmt.Sprintf("id: %d\nevent: reset\ndata: %s\n\n", seq, resetRaw)))
				} else {
					for _, e := range ring {
						if e.seq > req.since && h.visible(req.user, e.root) {
							initial = append(initial, e.frame)
						}
					}
				}
			}
			if req.user != nil {
				if e, ok := online[req.user.Email]; ok {
					e.Presence = Presence{}
					e.LastSeen = time.Now()
					e.User = *req.user
				} else {
					online[req.user.Email] = &onlineEntry{User: *req.user, LastSeen: time.Now()}
				}
				frame := presenceFrame("presence", *req.user, &Presence{})
				broadcast(frame, false)
			}
			req.reply <- &subReply{sub: sub, initial: initial}
		case req := <-h.unsubCh:
			if subs[req.sub] {
				delete(subs, req.sub)
				close(req.sub.ch)
			}
			if req.sub.authed {
				found := false
				for s := range subs {
					if s.authed && s.user.Email == req.sub.user.Email {
						found = true
						break
					}
				}
				if !found {
					if e, ok := online[req.sub.user.Email]; ok {
						delete(online, req.sub.user.Email)
						broadcast(presenceFrame("presence.leave", e.User, nil), false)
					}
				}
			}
		case req := <-h.presCh:
			email := req.user.Email
			if email == "" {
				continue
			}
			entry, ok := online[email]
			if !ok {
				entry = &onlineEntry{User: req.user}
				online[email] = entry
			}
			entry.User = req.user
			entry.Presence = req.p
			entry.LastSeen = time.Now()
			p := req.p
			broadcast(presenceFrame("presence", req.user, &p), false)
		case req := <-h.leaveCh:
			if e, ok := online[req.user.Email]; ok {
				delete(online, req.user.Email)
				broadcast(presenceFrame("presence.leave", e.User, nil), false)
			}
		case req := <-h.listCh:
			req.reply <- onlineUsers()
		}
	}
}

type Manager struct {
	mu         sync.Mutex
	hubs       map[uuid.UUID]*Hub
	ttl        time.Duration
	rootFilter func(space uuid.UUID, user *User, root uuid.UUID) bool
}

func NewManager() *Manager {
	return &Manager{hubs: map[uuid.UUID]*Hub{}, ttl: 30 * time.Second}
}

func (m *Manager) SetPresenceTTL(d time.Duration) {
	m.mu.Lock()
	m.ttl = d
	m.mu.Unlock()
}

func (m *Manager) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.hubs)
}

func (m *Manager) SetRootFilter(fn func(space uuid.UUID, user *User, root uuid.UUID) bool) {
	m.mu.Lock()
	m.rootFilter = fn
	hubs := make(map[uuid.UUID]*Hub, len(m.hubs))
	for sp, h := range m.hubs {
		hubs[sp] = h
	}
	m.mu.Unlock()
	for sp, h := range hubs {
		space := sp
		if fn == nil {
			h.SetFilter(nil)
			continue
		}
		h.SetFilter(func(user *User, root uuid.UUID) bool { return fn(space, user, root) })
	}
}

func (m *Manager) Hub(space uuid.UUID) *Hub {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.hubs[space]
	if h == nil {
		h = newHub(space, m.ttl)
		if m.rootFilter != nil {
			fn := m.rootFilter
			sp := space
			h.SetFilter(func(user *User, root uuid.UUID) bool { return fn(sp, user, root) })
		}
		m.hubs[space] = h
	}
	return h
}

func (m *Manager) BroadcastAll(typ string, data any) {
	m.mu.Lock()
	hubs := make([]*Hub, 0, len(m.hubs))
	for _, h := range m.hubs {
		hubs = append(hubs, h)
	}
	m.mu.Unlock()
	for _, h := range hubs {
		h.Publish(typ, data)
	}
}

func (m *Manager) LeaveAll(user User) {
	m.mu.Lock()
	hubs := make([]*Hub, 0, len(m.hubs))
	for _, h := range m.hubs {
		hubs = append(hubs, h)
	}
	m.mu.Unlock()
	for _, h := range hubs {
		h.Leave(user)
	}
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, h := range m.hubs {
		h.Stop()
	}
	m.hubs = map[uuid.UUID]*Hub{}
}
