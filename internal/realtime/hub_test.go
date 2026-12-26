package realtime

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
)

func waitFrame(t *testing.T, s *Subscription) []byte {
	t.Helper()
	select {
	case f, ok := <-s.C:
		if !ok {
			t.Fatal("subscription closed")
		}
		return f
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for frame")
		return nil
	}
}

func TestPublishReplayAndGap(t *testing.T) {
	t.Parallel()
	m := NewManager()
	defer m.Close()
	h := m.Hub(uuid.New())
	if s := h.Subscribe(0, nil); len(s.Initial) != 1 {
		t.Fatalf("expected hello only")
	} else if string(s.Initial[0]) == "" {
		t.Fatal("empty hello")
	} else {
		s.Close()
	}
	for i := 0; i < 5; i++ {
		if seq := h.Publish("node.upsert", map[string]int{"n": i}); seq != uint64(i+1) {
			t.Fatalf("seq = %d", seq)
		}
	}
	sub := h.Subscribe(2, nil)
	defer sub.Close()
	// hello + events 3,4,5
	if len(sub.Initial) != 4 {
		t.Fatalf("expected hello + 3 replay, got %d", len(sub.Initial))
	}
	for i, f := range sub.Initial[1:] {
		want := fmt.Sprintf("id: %d\n", i+3)
		if len(f) < len(want) || string(f[:len(want)]) != want {
			t.Fatalf("frame %d = %q", i, f)
		}
	}
	// live publish
	h.Publish("node.delete", map[string]string{"id": "x"})
	f := waitFrame(t, sub)
	if !contains(string(f), "id: 6\nevent: node.delete") {
		t.Fatalf("live frame = %q", f)
	}

	// force gap beyond ring
	h2 := m.Hub(uuid.New())
	for i := 0; i < RingSize+10; i++ {
		h2.Publish("node.upsert", map[string]int{"i": i})
	}
	g := h2.Subscribe(1, nil)
	defer g.Close()
	if len(g.Initial) != 2 {
		t.Fatalf("expected hello + reset, got %d", len(g.Initial))
	}
	if !contains(string(g.Initial[1]), "event: reset") {
		t.Fatalf("expected reset frame, got %q", g.Initial[1])
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestSlowSubscriberEvicted(t *testing.T) {
	t.Parallel()
	m := NewManager()
	defer m.Close()
	h := m.Hub(uuid.New())
	slow := h.Subscribe(0, nil)
	defer slow.Close()
	fast := h.Subscribe(0, nil)
	defer fast.Close()
	done := make(chan struct{})
	go func() {
		for i := 0; i < 200; i++ {
			h.Publish("node.upsert", map[string]int{"i": i})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publisher blocked by slow subscriber")
	}
	// drain fast and check it received all frames
	got := 0
	deadline := time.After(2 * time.Second)
	for got < 200 {
		select {
		case <-fast.C:
			got++
		case <-deadline:
			t.Fatalf("fast subscriber only got %d", got)
		}
	}
	// slow channel must eventually be closed
	closed := false
	for i := 0; i < 500; i++ {
		select {
		case _, ok := <-slow.C:
			if !ok {
				closed = true
			}
		default:
		}
		if closed {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !closed {
		t.Fatal("slow subscriber not evicted")
	}
}

func TestPresenceEphemeralAuthOnly(t *testing.T) {
	t.Parallel()
	m := NewManager()
	defer m.Close()
	h := m.Hub(uuid.New())
	anon := h.Subscribe(0, nil)
	defer anon.Close()
	user := &User{Email: "alice@example.com", Name: "Alice"}
	authed := h.Subscribe(0, user)
	defer authed.Close()
	_ = waitFrame(t, authed) // join presence frame
	h.Presence(*user, Presence{View: "node1", Cursor: &Point{X: 1, Y: 2}})
	f := waitFrame(t, authed)
	if !contains(string(f), "presence") || !contains(string(f), "node1") {
		t.Fatalf("expected presence frame: %q", f)
	}
	select {
	case f := <-anon.C:
		t.Fatalf("anonymous got presence: %q", f)
	case <-time.After(50 * time.Millisecond):
	}
	// presence is not replayed
	late := h.Subscribe(0, nil)
	defer late.Close()
	if len(late.Initial) != 1 {
		t.Fatalf("presence replayed into initial frames")
	}
	h.Leave(*user)
	f = waitFrame(t, authed)
	if !contains(string(f), "presence.leave") {
		t.Fatalf("expected leave frame: %q", f)
	}
}

func TestRootFilteredBroadcastAndReplay(t *testing.T) {
	t.Parallel()
	m := NewManager()
	defer m.Close()
	space := uuid.New()
	hidden, public := uuid.New(), uuid.New()
	m.SetRootFilter(func(sp uuid.UUID, u *User, root uuid.UUID) bool {
		if root == uuid.Nil {
			return true
		}
		if root == hidden {
			return u != nil && u.Email == "bob@example.com"
		}
		return true
	})
	h := m.Hub(space)
	anon := h.Subscribe(0, nil)
	defer anon.Close()
	bob := h.Subscribe(0, &User{Email: "bob@example.com"})
	defer bob.Close()
	_ = waitFrame(t, bob) // own presence join frame
	h.PublishRoot(hidden, "node.upsert", map[string]string{"id": "hidden"})
	h.PublishRoot(public, "node.upsert", map[string]string{"id": "public"})

	anonFrame := waitFrame(t, anon)
	if !contains(string(anonFrame), `"id":"public"`) || contains(string(anonFrame), `"id":"hidden"`) {
		t.Fatalf("anon live frame = %q", anonFrame)
	}
	bobFirst := waitFrame(t, bob)
	bobSecond := waitFrame(t, bob)
	if !contains(string(bobFirst), `"id":"hidden"`) || !contains(string(bobSecond), `"id":"public"`) {
		t.Fatalf("bob frames = %q / %q", bobFirst, bobSecond)
	}

	replayAnon := h.Subscribe(0, nil)
	defer replayAnon.Close()
	joined := string(replayAnon.Initial[0])
	_ = joined
	var replayText string
	for _, f := range replayAnon.Initial[1:] {
		replayText += string(f)
	}
	if !contains(replayText, `"id":"public"`) || contains(replayText, `"id":"hidden"`) {
		t.Fatalf("anon replay leaked hidden: %q", replayText)
	}
	replayBob := h.Subscribe(0, &User{Email: "bob@example.com"})
	defer replayBob.Close()
	var bobReplay string
	for _, f := range replayBob.Initial[1:] {
		bobReplay += string(f)
	}
	if !contains(bobReplay, `"id":"hidden"`) || !contains(bobReplay, `"id":"public"`) {
		t.Fatalf("bob replay = %q", bobReplay)
	}
}
