package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestACLDefaultsInheritanceListsAndWriterChecks(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	root := mustCreate(t, st, ctx, &Op{Actor: "alice@example.com", Title: "Root"})
	child := mustCreate(t, st, ctx, &Op{Actor: "alice@example.com", Parent: root.ID, Title: "Child"})

	if p := st.RootPermission(DefaultSpaceID, root.ID, "", false); p != PermView {
		t.Fatalf("anonymous default perm = %v, want view", p)
	}
	if p := st.RootPermission(DefaultSpaceID, root.ID, "bob@example.com", false); p != PermModify {
		t.Fatalf("authenticated default perm = %v, want modify", p)
	}
	if p := st.RootPermission(DefaultSpaceID, root.ID, "alice@example.com", false); p != PermAdmin {
		t.Fatalf("creator default perm = %v, want admin", p)
	}
	if _, p := st.NodePermission(DefaultSpaceID, child.ID, "", false); p != PermView {
		t.Fatalf("child does not inherit root perm: %v", p)
	}

	listOp := &Op{Type: OpCreateList, Actor: "bob@example.com", Name: "Team", Members: []string{"carol@example.com", "DAVE@example.com", "carol@example.com"}}
	if err := st.Do(ctx, listOp); err != nil {
		t.Fatalf("create list: %v", err)
	}
	list := listOp.ResultList
	if list == nil || len(list.Members) != 2 || list.Members[0] != "carol@example.com" || list.Members[1] != "dave@example.com" {
		t.Fatalf("normalized list = %+v", list)
	}

	// Restrict root: only alice admin, bob view, list members modify.
	aclOp := &Op{Type: OpSetACL, Space: DefaultSpaceID, NodeID: root.ID, Actor: "alice@example.com", ACL: []ACLEntry{
		{Principal: "user:alice@example.com", Permission: PermAdmin},
		{Principal: "user:bob@example.com", Permission: PermView},
		{Principal: "list:" + list.ID.String(), Permission: PermModify},
	}}
	if err := st.Do(ctx, aclOp); err != nil {
		t.Fatalf("set acl: %v", err)
	}
	if p := st.RootPermission(DefaultSpaceID, root.ID, "", false); p != PermNone {
		t.Fatalf("anonymous restricted perm = %v", p)
	}
	if p := st.RootPermission(DefaultSpaceID, root.ID, "bob@example.com", false); p != PermView {
		t.Fatalf("bob perm = %v, want view", p)
	}
	if p := st.RootPermission(DefaultSpaceID, root.ID, "dave@example.com", false); p != PermModify {
		t.Fatalf("dave list perm = %v, want modify", p)
	}
	if p := st.RootPermission(DefaultSpaceID, root.ID, "erin@example.com", false); p != PermNone {
		t.Fatalf("erin perm = %v, want none", p)
	}
	if p := st.RootPermission(DefaultSpaceID, root.ID, "", true); p != PermAdmin {
		t.Fatalf("global admin perm = %v", p)
	}

	// Writer enforces: bob (view) cannot add or delete; dave (list modify) can add, cannot delete.
	if err := st.Do(ctx, &Op{Type: OpCreateNode, Space: DefaultSpaceID, Parent: root.ID, Actor: "bob@example.com", Title: "Nope"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("bob create err = %v, want forbidden", err)
	}
	if err := st.Do(ctx, &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: child.ID, Actor: "bob@example.com"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("bob delete err = %v, want forbidden", err)
	}
	added := mustCreate(t, st, ctx, &Op{Actor: "dave@example.com", Parent: root.ID, Title: "By Dave"})
	if err := st.Do(ctx, &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: added.ID, Actor: "dave@example.com"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("dave delete err = %v, want forbidden", err)
	}

	// Deleting the list removes its ACL grant.
	delList := &Op{Type: OpDeleteList, Actor: "bob@example.com", ListID: list.ID}
	if err := st.Do(ctx, delList); err != nil {
		t.Fatalf("delete list: %v", err)
	}
	if p := st.RootPermission(DefaultSpaceID, root.ID, "dave@example.com", false); p != PermNone {
		t.Fatalf("dave after list delete = %v, want none", p)
	}
	if _, ok := st.Image(DefaultSpaceID).ACL[root.ID]; !ok {
		t.Fatal("acl map missing root")
	}

	// Non-creator non-admin cannot edit lists; global admin can.
	otherList := &Op{Type: OpCreateList, Actor: "bob@example.com", Name: "Other", Members: []string{"erin@example.com"}}
	if err := st.Do(ctx, otherList); err != nil {
		t.Fatalf("create other list: %v", err)
	}
	if err := st.Do(ctx, &Op{Type: OpUpdateList, Actor: "dave@example.com", ListID: otherList.ResultList.ID, Name: "Hacked", Members: nil}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-owner update err = %v, want forbidden", err)
	}
	if err := st.Do(ctx, &Op{Type: OpUpdateList, Actor: "admin@example.com", ActorAdmin: true, ListID: otherList.ResultList.ID, Name: "Renamed", Members: []string{"erin@example.com", "frank@example.com"}}); err != nil {
		t.Fatalf("admin update list: %v", err)
	}

	// Explicit empty ACL means only global admin has access (no fallback default).
	emptyOp := &Op{Type: OpSetACL, Space: DefaultSpaceID, NodeID: root.ID, Actor: "admin@example.com", ActorAdmin: true, ACL: []ACLEntry{}}
	if err := st.Do(ctx, emptyOp); err != nil {
		t.Fatalf("set empty acl: %v", err)
	}
	if p := st.RootPermission(DefaultSpaceID, root.ID, "alice@example.com", false); p != PermNone {
		t.Fatalf("alice after empty acl = %v, want none", p)
	}
	if p := st.RootPermission(DefaultSpaceID, root.ID, "", true); p != PermAdmin {
		t.Fatalf("global admin after empty acl = %v", p)
	}
}

func TestACLOnlyOnRootAndMoveBoundaries(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	rootA := mustCreate(t, st, ctx, &Op{Actor: "alice@example.com", Title: "A"})
	rootB := mustCreate(t, st, ctx, &Op{Actor: "alice@example.com", Title: "B"})
	child := mustCreate(t, st, ctx, &Op{Actor: "alice@example.com", Parent: rootA.ID, Title: "Child"})

	if err := st.Do(ctx, &Op{Type: OpSetACL, Space: DefaultSpaceID, NodeID: child.ID, Actor: "alice@example.com", ACL: []ACLEntry{{Principal: "public", Permission: PermView}}}); !errors.Is(err, ErrValidation) {
		t.Fatalf("acl on non-root err = %v, want validation", err)
	}

	// Restrict A to bob admin.
	if err := st.Do(ctx, &Op{Type: OpSetACL, Space: DefaultSpaceID, NodeID: rootA.ID, Actor: "alice@example.com", ACL: []ACLEntry{
		{Principal: "user:bob@example.com", Permission: PermAdmin},
		{Principal: "public", Permission: PermView},
	}}); err != nil {
		t.Fatalf("set acl A: %v", err)
	}
	// Promote child to root: copies source root ACL.
	promote := &Op{Type: OpMoveNode, Space: DefaultSpaceID, NodeID: child.ID, Parent: uuid.Nil, Pos: 1, Actor: "bob@example.com"}
	if err := st.Do(ctx, promote); err != nil {
		t.Fatalf("promote: %v", err)
	}
	img := st.Image(DefaultSpaceID)
	if len(img.ACL[child.ID]) != 2 {
		t.Fatalf("promoted root ACL = %+v", img.ACL[child.ID])
	}
	if p := st.RootPermission(DefaultSpaceID, child.ID, "bob@example.com", false); p != PermAdmin {
		t.Fatalf("promoted root bob perm = %v", p)
	}

	// Demote root B under rootA (default ACL allows alice modify, alice is A admin).
	demote := &Op{Type: OpMoveNode, Space: DefaultSpaceID, NodeID: rootB.ID, Parent: rootA.ID, Pos: 1, Actor: "admin@example.com", ActorAdmin: true}
	if err := st.Do(ctx, demote); err != nil {
		t.Fatalf("demote: %v", err)
	}
	img = st.Image(DefaultSpaceID)
	if len(img.ACL[rootB.ID]) != 0 {
		t.Fatalf("demoted root ACL not dropped: %+v", img.ACL[rootB.ID])
	}

	// Cross-root move requires admin on source and modify on destination.
	rootC := mustCreate(t, st, ctx, &Op{Actor: "alice@example.com", Title: "C"})
	x := mustCreate(t, st, ctx, &Op{Actor: "bob@example.com", Parent: rootA.ID, Title: "X"})
	if err := st.Do(ctx, &Op{Type: OpMoveNode, Space: DefaultSpaceID, NodeID: x.ID, Parent: rootC.ID, Actor: "carol@example.com"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("carol cross-root move err = %v, want forbidden", err)
	}
	if err := st.Do(ctx, &Op{Type: OpMoveNode, Space: DefaultSpaceID, NodeID: x.ID, Parent: rootC.ID, Actor: "bob@example.com"}); err != nil {
		t.Fatalf("bob cross-root move: %v", err)
	}
}

func TestTrashACLSnapshotRestoreAndPurge(t *testing.T) {
	t.Parallel()
	st, ctx := testStore(t)
	root := mustCreate(t, st, ctx, &Op{Actor: "alice@example.com", Title: "Root"})
	if err := st.Do(ctx, &Op{Type: OpSetACL, Space: DefaultSpaceID, NodeID: root.ID, Actor: "alice@example.com", ACL: []ACLEntry{
		{Principal: "user:alice@example.com", Permission: PermAdmin},
	}}); err != nil {
		t.Fatalf("set acl: %v", err)
	}
	child := mustCreate(t, st, ctx, &Op{Actor: "alice@example.com", Parent: root.ID, Title: "Child"})
	delChild := &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: child.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, delChild); err != nil {
		t.Fatalf("delete child: %v", err)
	}
	items, err := st.ListTrash(ctx, DefaultSpaceID)
	if err != nil || len(items) != 1 || len(items[0].ACL) != 1 {
		t.Fatalf("trash list = %+v err=%v", items, err)
	}
	// Non-admin cannot restore or purge.
	if err := st.Do(ctx, &Op{Type: OpRestoreTrash, Space: DefaultSpaceID, TrashID: delChild.ResultTrashID, Actor: "bob@example.com"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("bob restore err = %v, want forbidden", err)
	}
	if err := st.Do(ctx, &Op{Type: OpPurgeTrash, Space: DefaultSpaceID, TrashID: delChild.ResultTrashID, Actor: "bob@example.com"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("bob purge err = %v, want forbidden", err)
	}
	if err := st.Do(ctx, &Op{Type: OpRestoreTrash, Space: DefaultSpaceID, TrashID: delChild.ResultTrashID, Actor: "alice@example.com"}); err != nil {
		t.Fatalf("alice restore child: %v", err)
	}

	// Delete the root, restore as root: saved ACL returns.
	delRoot := &Op{Type: OpDeleteNode, Space: DefaultSpaceID, NodeID: root.ID, Actor: "alice@example.com"}
	if err := st.Do(ctx, delRoot); err != nil {
		t.Fatalf("delete root: %v", err)
	}
	if p := st.RootPermission(DefaultSpaceID, root.ID, "alice@example.com", false); p != PermNone {
		t.Fatalf("deleted root perm = %v", p)
	}
	if err := st.Do(ctx, &Op{Type: OpRestoreTrash, Space: DefaultSpaceID, TrashID: delRoot.ResultTrashID, Actor: "alice@example.com"}); err != nil {
		t.Fatalf("restore root: %v", err)
	}
	if p := st.RootPermission(DefaultSpaceID, root.ID, "alice@example.com", false); p != PermAdmin {
		t.Fatalf("restored root alice perm = %v, want admin", p)
	}
	if p := st.RootPermission(DefaultSpaceID, root.ID, "", false); p != PermNone {
		t.Fatalf("restored root anon perm = %v, want none", p)
	}
}

func TestMigrationBackfillsExistingRootACL(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.db")
	seeded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = seeded.Close()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE meta SET value = 4 WHERE key = 'schema_version'`); err != nil {
		t.Fatal(err)
	}
	rootID := uuid.New()
	if _, err := db.Exec(`INSERT INTO nodes(id, space_id, parent_id, pos, depth, child_count, kind, title, subtitle,
		created_at, created_by, updated_at, updated_by) VALUES(?,?,NULL,1,1,0,0,'Legacy','',1,'alice@example.com',1,'alice@example.com')`,
		rootID[:], DefaultSpaceID[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM node_acl`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if p := st.RootPermission(DefaultSpaceID, rootID, "", false); p != PermView {
		t.Fatalf("legacy anon perm = %v", p)
	}
	if p := st.RootPermission(DefaultSpaceID, rootID, "bob@example.com", false); p != PermModify {
		t.Fatalf("legacy authenticated perm = %v", p)
	}
	if p := st.RootPermission(DefaultSpaceID, rootID, "alice@example.com", false); p != PermAdmin {
		t.Fatalf("legacy creator perm = %v", p)
	}
}
