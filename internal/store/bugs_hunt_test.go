package store

import (
	"testing"

	"github.com/google/uuid"
)

func upsertsByID(changes []Change) map[uuid.UUID]*Node {
	out := map[uuid.UUID]*Node{}
	for _, ch := range changes {
		if ch.Type == "node.upsert" && ch.Node != nil {
			out[ch.Node.ID] = ch.Node
		}
	}
	return out
}

func hasNodeDelete(changes []Change, id uuid.UUID) bool {
	for _, ch := range changes {
		if ch.Type == "node.delete" && ch.NodeID == id {
			return true
		}
	}
	return false
}

func TestStructuralChangesIncludeParentsAndShiftedSiblings(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	var events []Change
	st.SetPublisher(func(space uuid.UUID, changes []Change) {
		events = append(events, changes...)
	})
	run := func(fn func() error) []Change {
		events = nil
		if err := fn(); err != nil {
			t.Fatalf("op failed: %v", err)
		}
		return append([]Change(nil), events...)
	}
	actor := "alice@example.com"

	p := mustCreate(t, st, ctx, &Op{Title: "P"})
	c1 := mustCreate(t, st, ctx, &Op{Parent: p.ID, Title: "C1"})
	c2 := mustCreate(t, st, ctx, &Op{Parent: p.ID, Title: "C2", Pos: 1})

	// Creating C3 at pos 1 shifts C1 and C2 and updates the parent count.
	createOp := &Op{Type: OpCreateNode, Space: DefaultSpaceID, Parent: p.ID, Pos: 1, Title: "C3", Actor: actor}
	createResp := run(func() error { return st.Do(ctx, createOp) })
	c3 := createOp.ResultNode
	byID := upsertsByID(createResp)
	if n := byID[c3.ID]; n == nil {
		t.Fatalf("create event missing new node: %+v", byID)
	}
	if n := byID[p.ID]; n == nil || n.ChildCount != 3 {
		t.Fatalf("create event missing parent child_count=3: %+v", byID[p.ID])
	}
	if n := byID[c1.ID]; n == nil || n.Pos != 3 {
		t.Fatalf("create event missing shifted sibling c1 pos=3: %+v", byID[c1.ID])
	}
	if n := byID[c2.ID]; n == nil || n.Pos != 2 {
		t.Fatalf("create event missing shifted sibling c2 pos=2: %+v", byID[c2.ID])
	}

	// Reordering within the same parent shifts the other siblings.
	moveResp := run(func() error {
		return st.Do(ctx, &Op{Type: OpMoveNode, Space: DefaultSpaceID, NodeID: c3.ID, Parent: p.ID, Pos: 3, Actor: actor})
	})
	byID = upsertsByID(moveResp)
	if n := byID[c3.ID]; n == nil || n.Pos != 3 {
		t.Fatalf("move event missing moved node: %+v", byID[c3.ID])
	}
	if n := byID[c1.ID]; n == nil || n.Pos != 2 {
		t.Fatalf("move event missing shifted sibling c1 pos=2: %+v", byID[c1.ID])
	}
	if n := byID[c2.ID]; n == nil || n.Pos != 1 {
		t.Fatalf("move event missing shifted sibling c2 pos=1: %+v", byID[c2.ID])
	}

	// Moving C3 to root updates the old parent child_count.
	rootMove := run(func() error {
		return st.Do(ctx, &Op{Type: OpMoveNode, Space: DefaultSpaceID, NodeID: c3.ID, Parent: uuid.Nil, Actor: actor})
	})
	byID = upsertsByID(rootMove)
	if n := byID[p.ID]; n == nil || n.ChildCount != 2 {
		t.Fatalf("move-to-root event missing old parent child_count=2: %+v", byID[p.ID])
	}
	if n := byID[c3.ID]; n == nil || n.Parent != uuid.Nil || n.Pos != 2 {
		t.Fatalf("move-to-root event missing moved node: %+v", byID[c3.ID])
	}

	// Deleting the first child shifts C1 and updates the parent count.
	delResp := run(func() error {
		return st.Do(ctx, &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: c2.ID, Actor: actor})
	})
	byID = upsertsByID(delResp)
	if !hasNodeDelete(delResp, c2.ID) {
		t.Fatalf("delete event missing node.delete")
	}
	if n := byID[p.ID]; n == nil || n.ChildCount != 1 {
		t.Fatalf("delete event missing parent child_count=1: %+v", byID[p.ID])
	}
	if n := byID[c1.ID]; n == nil || n.Pos != 1 {
		t.Fatalf("delete event missing shifted sibling c1 pos=1: %+v", byID[c1.ID])
	}

	// Deleting root P shifts root sibling C3 down to pos 1.
	delP := &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: p.ID, Actor: actor}
	delPResp := run(func() error { return st.Do(ctx, delP) })
	byID = upsertsByID(delPResp)
	if n := byID[c3.ID]; n == nil || n.Pos != 1 {
		t.Fatalf("root delete event missing shifted root pos=1: %+v", byID[c3.ID])
	}

	// Restoring P at root pos 1 shifts C3 back to pos 2.
	rest := &Op{Type: OpRestoreTrash, Space: DefaultSpaceID, TrashID: delP.ResultTrashID, TargetPos: 1, Actor: actor}
	restResp := run(func() error { return st.Do(ctx, rest) })
	byID = upsertsByID(restResp)
	if n := byID[p.ID]; n == nil || n.Pos != 1 || n.ChildCount != 1 {
		t.Fatalf("restore event missing restored parent: %+v", byID[p.ID])
	}
	if n := byID[c1.ID]; n == nil || n.Parent != p.ID {
		t.Fatalf("restore event missing restored child: %+v", byID[c1.ID])
	}
	if n := byID[c3.ID]; n == nil || n.Pos != 2 {
		t.Fatalf("restore event missing shifted root pos=2: %+v", byID[c3.ID])
	}
}
