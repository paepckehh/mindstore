package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"paepcke.de/mindstore/internal/filestore"
)

// Restore of a subtree whose original parent was deleted and purged in the
// meantime must fall back to root level instead of failing with ErrNotFound.
func TestTrashRestoreAfterParentPurge(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)

	parent := mustCreate(t, st, ctx, &Op{Title: "P"})
	child := mustCreate(t, st, ctx, &Op{Parent: parent.ID, Title: "X"})

	delX := &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: child.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, delX); err != nil {
		t.Fatalf("delete child: %v", err)
	}
	delP := &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: parent.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, delP); err != nil {
		t.Fatalf("delete parent: %v", err)
	}
	purgeP := &Op{Type: OpPurgeTrash, Space: DefaultSpaceID, TrashID: delP.ResultTrashID, Actor: "alice@example.com"}
	if err := st.Do(ctx, purgeP); err != nil {
		t.Fatalf("purge parent: %v", err)
	}

	rest := &Op{Type: OpRestoreTrash, Space: DefaultSpaceID, TrashID: delX.ResultTrashID, Actor: "alice@example.com"}
	if err := st.Do(ctx, rest); err != nil {
		t.Fatalf("restore after parent purge: %v", err)
	}
	img := st.Image(DefaultSpaceID)
	n, ok := img.Nodes[child.ID]
	if !ok {
		t.Fatal("restored node missing from image")
	}
	if n.Parent != uuid.Nil {
		t.Fatalf("expected root-level restore, got parent %s", n.Parent)
	}
	if n.Depth != 1 {
		t.Fatalf("expected depth 1, got %d", n.Depth)
	}

	// Sanity: restore with an existing parent still keeps the original parent.
	keep := mustCreate(t, st, ctx, &Op{Title: "Q"})
	kid := mustCreate(t, st, ctx, &Op{Parent: keep.ID, Title: "Y"})
	delK := &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: kid.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, delK); err != nil {
		t.Fatal(err)
	}
	rest2 := &Op{Type: OpRestoreTrash, Space: DefaultSpaceID, TrashID: delK.ResultTrashID, Actor: "alice@example.com"}
	if err := st.Do(ctx, rest2); err != nil {
		t.Fatalf("restore with live parent: %v", err)
	}
	if img2 := st.Image(DefaultSpaceID); img2.Nodes[kid.ID].Parent != keep.ID {
		t.Fatalf("live-parent restore changed parent: %s", img2.Nodes[kid.ID].Parent)
	}
}

// TrashTTL < 0 must disable automatic purge entirely; == 0 keeps the 30d default.
func TestMaintenanceTrashPurgeDisableSentinel(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	_, err := filestore.New(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	n := mustCreate(t, st, ctx, &Op{Title: "old"})
	del := &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: n.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, del); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(60 * 24 * time.Hour)

	rep, err := st.RunMaintenance(ctx, MaintenanceConfig{TrashTTL: -time.Hour, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("maintenance: %v", err)
	}
	if rep.TrashPurged != 0 {
		t.Fatalf("disabled purge removed rows: %d", rep.TrashPurged)
	}
	items, err := st.ListTrash(ctx, DefaultSpaceID)
	if err != nil || len(items) != 1 {
		t.Fatalf("trash must survive disabled purge: %+v %v", items, err)
	}
	var purgeStep *StepResult
	for i := range rep.Steps {
		if rep.Steps[i].Name == "trash_purge" {
			purgeStep = &rep.Steps[i]
		}
	}
	if purgeStep == nil || !purgeStep.OK || purgeStep.Detail != "disabled (TrashTTL < 0)" {
		t.Fatalf("trash_purge step not reported as disabled: %+v", purgeStep)
	}

	// Explicit purge still works with purging disabled.
	purge := &Op{Type: OpPurgeTrash, Space: DefaultSpaceID, TrashID: del.ResultTrashID, Actor: "alice@example.com"}
	if err := st.Do(ctx, purge); err != nil {
		t.Fatalf("explicit purge with disabled auto-purge: %v", err)
	}
	if items, _ := st.ListTrash(ctx, DefaultSpaceID); len(items) != 0 {
		t.Fatalf("explicit purge did not remove item")
	}

	// Zero TTL still maps to the 30d default (no accidental immediate purge).
	if _, err := st.RunMaintenance(ctx, MaintenanceConfig{TrashTTL: 0, Now: func() time.Time { return now }}); err != nil {
		t.Fatalf("default ttl maintenance: %v", err)
	}
	if items, _ := st.ListTrash(ctx, DefaultSpaceID); len(items) != 0 {
		t.Fatalf("unexpected trash rows: %+v", items)
	}
}
