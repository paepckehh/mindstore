package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
)

type trashNode struct {
	ID         uuid.UUID `json:"id"`
	Parent     uuid.UUID `json:"parent_id"`
	Pos        uint16    `json:"pos"`
	Depth      uint16    `json:"depth"`
	ChildCount uint16    `json:"child_count"`
	Kind       Kind      `json:"kind"`
	Title      string    `json:"title"`
	Subtitle   string    `json:"subtitle"`
	Content    Sum       `json:"content_hash"`
	HasIndex   bool      `json:"has_index,omitempty"`
	Bookmark   *Bookmark `json:"bookmark,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	CreatedBy  string    `json:"created_by"`
	UpdatedBy  string    `json:"updated_by"`
}

type trashPayload struct {
	RootID        uuid.UUID   `json:"root_id"`
	RootCreatedBy string      `json:"root_created_by,omitempty"`
	ACL           []ACLEntry  `json:"acl"`
	Nodes         []trashNode `json:"nodes"`
}

func applyOp(tx *sql.Tx, op *Op, now time.Time) ([]Change, error) {
	switch op.Type {
	case OpFlush:
		return nil, nil
	case OpCreateNode:
		return opCreateNode(tx, op, now)
	case OpUpdateNode:
		return opUpdateNode(tx, op, now)
	case OpMoveNode:
		return opMoveNode(tx, op, now)
	case OpDeleteNode:
		return opDeleteNode(tx, op, now)
	case OpRestoreTrash:
		return opRestoreTrash(tx, op, now)
	case OpPurgeTrash:
		return opPurgeTrash(tx, op, now)
	case OpCreateSpace:
		return opCreateSpace(tx, op, now)
	case OpRenameSpace:
		return opRenameSpace(tx, op, now)
	case OpIndexNode:
		return nil, opIndexNode(tx, op)
	case OpDeleteIndex, OpResetIndex:
		return nil, opDeleteIndex(tx, op)
	case OpSetACL:
		return opSetACL(tx, op, now)
	case OpCreateList:
		return opCreateList(tx, op, now)
	case OpUpdateList:
		return opUpdateList(tx, op, now)
	case OpDeleteList:
		return opDeleteList(tx, op, now)
	default:
		return nil, fmt.Errorf("%w: unknown op type", ErrValidation)
	}
}

func validateTitle(t string) error {
	n := utf8.RuneCountInString(t)
	if n < 1 || n > 256 {
		return fmt.Errorf("%w: title length 1..256", ErrValidation)
	}
	return nil
}

func validateSubtitle(t string) error {
	if utf8.RuneCountInString(t) > 1024 {
		return fmt.Errorf("%w: subtitle too long", ErrValidation)
	}
	return nil
}

func validateKind(k Kind) error {
	if k > KindOffice {
		return fmt.Errorf("%w: unknown kind", ErrValidation)
	}
	return nil
}

func validateBookmark(b *Bookmark) error {
	if b == nil {
		return fmt.Errorf("%w: bookmark required", ErrValidation)
	}
	u, err := url.Parse(strings.TrimSpace(b.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w: bookmark URL must be http or https", ErrValidation)
	}
	if len(b.URL) > 2048 {
		return fmt.Errorf("%w: bookmark URL too long", ErrValidation)
	}
	return nil
}

func uuidPtrArg(u uuid.UUID) any {
	if u == uuid.Nil {
		return nil
	}
	b := make([]byte, 16)
	copy(b, u[:])
	return b
}

func spaceExistsTx(tx *sql.Tx, space uuid.UUID) (bool, error) {
	var one int
	err := tx.QueryRow(`SELECT 1 FROM spaces WHERE id = ?`, space[:]).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func getSpaceTx(tx *sql.Tx, id uuid.UUID) (*Space, error) {
	sp, err := scanSpace(tx.QueryRow(`SELECT id, name, created_at, created_by FROM spaces WHERE id = ?`, id[:]))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return sp, err
}

func countRootsTx(tx *sql.Tx, space uuid.UUID) (int, error) {
	var n int
	err := tx.QueryRow(`SELECT COUNT(*) FROM nodes WHERE space_id = ? AND parent_id IS NULL`, space[:]).Scan(&n)
	return n, err
}

func getBookmarkTx(tx *sql.Tx, nodeID uuid.UUID) (*Bookmark, error) {
	var url string
	var checked int64
	var fav []byte
	err := tx.QueryRow(`SELECT url, checked_at, favicon_hash FROM bookmarks WHERE node_id = ?`, nodeID[:]).Scan(&url, &checked, &fav)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Bookmark{URL: url, CheckedAt: time.Unix(0, checked).UTC(), Favicon: sumFromBytes(fav)}, nil
}

func loadNodeTx(tx *sql.Tx, space, id uuid.UUID) (*Node, error) {
	var idB, spaceB, parentB, contentB []byte
	var pos, depth, childCount, kind, hasIndex int
	var title, subtitle, createdBy, updatedBy string
	var createdAt, updatedAt int64
	err := tx.QueryRow(`SELECT id, space_id, parent_id, pos, depth, child_count, kind, title, subtitle,
		content_hash, has_index_text, created_at, created_by, updated_at, updated_by
		FROM nodes WHERE id = ? AND space_id = ?`, id[:], space[:]).Scan(
		&idB, &spaceB, &parentB, &pos, &depth, &childCount, &kind, &title, &subtitle,
		&contentB, &hasIndex, &createdAt, &createdBy, &updatedAt, &updatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var parent uuid.UUID
	if len(parentB) > 0 {
		parent, err = uuid.FromBytes(parentB)
		if err != nil {
			return nil, err
		}
	}
	n := &Node{
		ID: id, Space: space, Parent: parent, Pos: uint16(pos), Depth: uint16(depth),
		ChildCount: uint16(childCount), Kind: Kind(kind), Title: title, Subtitle: subtitle,
		Content: sumFromBytes(contentB), HasIndex: hasIndex != 0,
		CreatedAt: time.Unix(0, createdAt).UTC(), CreatedBy: createdBy,
		UpdatedAt: time.Unix(0, updatedAt).UTC(), UpdatedBy: updatedBy,
	}
	bm, err := getBookmarkTx(tx, id)
	if err != nil {
		return nil, err
	}
	n.Bookmark = bm
	return n, nil
}

func insertNodeTx(tx *sql.Tx, n *Node) error {
	hasIndex := 0
	if n.HasIndex {
		hasIndex = 1
	}
	_, err := tx.Exec(`INSERT INTO nodes(id, space_id, parent_id, pos, depth, child_count, kind, title, subtitle,
		content_hash, has_index_text, created_at, created_by, updated_at, updated_by) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		n.ID[:], n.Space[:], uuidPtrArg(n.Parent), n.Pos, n.Depth, n.ChildCount, uint8(n.Kind), n.Title, n.Subtitle,
		sumBytes(n.Content), hasIndex, n.CreatedAt.UnixNano(), n.CreatedBy, n.UpdatedAt.UnixNano(), n.UpdatedBy)
	return err
}

func upsertBookmarkTx(tx *sql.Tx, nodeID uuid.UUID, b *Bookmark) error {
	_, err := tx.Exec(`INSERT INTO bookmarks(node_id, url, checked_at, favicon_hash) VALUES(?,?,?,?)
		ON CONFLICT(node_id) DO UPDATE SET url = excluded.url, checked_at = excluded.checked_at, favicon_hash = excluded.favicon_hash`,
		nodeID[:], b.URL, b.CheckedAt.UnixNano(), sumBytes(b.Favicon))
	return err
}

func faviconMedia(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return "image/x-icon"
	}
	return v
}

func addBlobRef(tx *sql.Tx, sum Sum, size int64, media, encoding string, now int64) error {
	if sum.IsZero() {
		return nil
	}
	if size < 0 {
		size = 0
	}
	_, err := tx.Exec(`INSERT INTO blobs(hash, size, media_type, encoding, refcount, created_at) VALUES(?,?,?,?,1,?)
		ON CONFLICT(hash) DO UPDATE SET refcount = refcount + 1`, sum[:], size, media, encoding, now)
	return err
}

func decBlobRef(tx *sql.Tx, sum Sum) error {
	if sum.IsZero() {
		return nil
	}
	res, err := tx.Exec(`DELETE FROM blobs WHERE hash = ? AND refcount = 1`, sum[:])
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	_, err = tx.Exec(`UPDATE blobs SET refcount = refcount - 1 WHERE hash = ?`, sum[:])
	return err
}

func shiftInsertTx(tx *sql.Tx, space, parent uuid.UUID, at int) ([]uuid.UUID, error) {
	var rows *sql.Rows
	var err error
	if parent == uuid.Nil {
		rows, err = tx.Query(`SELECT id FROM nodes WHERE space_id = ? AND parent_id IS NULL AND pos >= ? ORDER BY pos DESC`, space[:], at)
	} else {
		rows, err = tx.Query(`SELECT id FROM nodes WHERE space_id = ? AND parent_id = ? AND pos >= ? ORDER BY pos DESC`, space[:], parent[:], at)
	}
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			rows.Close()
			return nil, err
		}
		u, err := uuid.FromBytes(b)
		if err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, u)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for _, id := range ids {
		if _, err := tx.Exec(`UPDATE nodes SET pos = pos + 1 WHERE id = ?`, id[:]); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

func shiftRemoveTx(tx *sql.Tx, space, parent uuid.UUID, removedPos int) ([]uuid.UUID, error) {
	var rows *sql.Rows
	var err error
	if parent == uuid.Nil {
		rows, err = tx.Query(`SELECT id FROM nodes WHERE space_id = ? AND parent_id IS NULL AND pos > ? ORDER BY pos ASC`, space[:], removedPos)
	} else {
		rows, err = tx.Query(`SELECT id FROM nodes WHERE space_id = ? AND parent_id = ? AND pos > ? ORDER BY pos ASC`, space[:], parent[:], removedPos)
	}
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			rows.Close()
			return nil, err
		}
		u, err := uuid.FromBytes(b)
		if err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, u)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for _, id := range ids {
		if _, err := tx.Exec(`UPDATE nodes SET pos = pos - 1 WHERE id = ?`, id[:]); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

func nodeUpsertChangesTx(tx *sql.Tx, space uuid.UUID, ids []uuid.UUID, skip map[uuid.UUID]bool) ([]Change, error) {
	var out []Change
	for _, id := range ids {
		if id == uuid.Nil || skip[id] {
			continue
		}
		skip[id] = true
		n, err := loadNodeTx(tx, space, id)
		if err != nil {
			return nil, err
		}
		out = append(out, Change{Type: "node.upsert", Node: n})
	}
	return out, nil
}

func opCreateNode(tx *sql.Tx, op *Op, now time.Time) ([]Change, error) {
	if op.Space == uuid.Nil {
		return nil, fmt.Errorf("%w: space required", ErrValidation)
	}
	if err := ValidateActor(op.Actor); err != nil {
		return nil, err
	}
	ok, err := spaceExistsTx(tx, op.Space)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	if err := validateKind(op.Kind); err != nil {
		return nil, err
	}
	if err := validateTitle(op.Title); err != nil {
		return nil, err
	}
	if err := validateSubtitle(op.Subtitle); err != nil {
		return nil, err
	}
	if op.Kind == KindBookmark {
		if err := validateBookmark(op.Bookmark); err != nil {
			return nil, err
		}
	} else if op.Bookmark != nil {
		if err := validateBookmark(op.Bookmark); err != nil {
			return nil, err
		}
	}

	var depth, count int
	if op.Parent == uuid.Nil {
		count, err = countRootsTx(tx, op.Space)
		if err != nil {
			return nil, err
		}
		if count >= MaxRoots {
			return nil, fmt.Errorf("%w: root limit", ErrLimit)
		}
		depth = 1
	} else {
		parent, err := loadNodeTx(tx, op.Space, op.Parent)
		if err != nil {
			return nil, err
		}
		if parent.ChildCount >= MaxChildren {
			return nil, fmt.Errorf("%w: child limit", ErrLimit)
		}
		if _, err := requireNodePermTx(tx, op.Space, op.Parent, op.Actor, op.ActorAdmin, PermModify); err != nil {
			return nil, err
		}
		depth = int(parent.Depth) + 1
		if depth > MaxDepth {
			return nil, fmt.Errorf("%w: depth limit", ErrLimit)
		}
		count = int(parent.ChildCount)
	}
	pos := count + 1
	if op.Pos != 0 {
		if int(op.Pos) > count+1 || int(op.Pos) < 1 {
			return nil, fmt.Errorf("%w: position out of range", ErrValidation)
		}
		pos = int(op.Pos)
	}
	shifted, err := shiftInsertTx(tx, op.Space, op.Parent, pos)
	if err != nil {
		return nil, err
	}
	id := op.NodeID
	if id == uuid.Nil {
		var err error
		id, err = uuid.NewRandom()
		if err != nil {
			return nil, err
		}
	}
	n := &Node{
		ID: id, Space: op.Space, Parent: op.Parent, Pos: uint16(pos), Depth: uint16(depth),
		Kind: op.Kind, Title: op.Title, Subtitle: op.Subtitle, Content: op.Content,
		HasIndex:  op.IndexText != "",
		CreatedAt: now, UpdatedAt: now, CreatedBy: op.Actor, UpdatedBy: op.Actor,
	}
	nowN := now.UnixNano()
	if !op.Content.IsZero() {
		if err := addBlobRef(tx, op.Content, op.ContentSize, op.ContentMediaType, op.ContentEncoding, nowN); err != nil {
			return nil, err
		}
	}
	if err := insertNodeTx(tx, n); err != nil {
		return nil, err
	}
	if op.Parent == uuid.Nil {
		if err := insertDefaultACLTx(tx, id, op.Actor, now); err != nil {
			return nil, err
		}
	}
	if op.Parent != uuid.Nil {
		if _, err := tx.Exec(`UPDATE nodes SET child_count = child_count + 1 WHERE id = ?`, op.Parent[:]); err != nil {
			return nil, err
		}
	}
	if op.Bookmark != nil {
		bm := *op.Bookmark
		bm.URL = strings.TrimSpace(bm.URL)
		if bm.CheckedAt.IsZero() {
			bm.CheckedAt = now
		}
		if !bm.Favicon.IsZero() {
			if err := addBlobRef(tx, bm.Favicon, 0, faviconMedia(op.FaviconMedia), "", nowN); err != nil {
				return nil, err
			}
		}
		if err := upsertBookmarkTx(tx, id, &bm); err != nil {
			return nil, err
		}
	}
	loaded, err := loadNodeTx(tx, op.Space, id)
	if err != nil {
		return nil, err
	}
	op.ResultNode = loaded
	changes := nodeChangesOfType("node.upsert", loaded)
	skip := map[uuid.UUID]bool{loaded.ID: true}
	if op.Parent != uuid.Nil {
		parent, err := loadNodeTx(tx, op.Space, op.Parent)
		if err != nil {
			return nil, err
		}
		skip[parent.ID] = true
		changes = append(changes, Change{Type: "node.upsert", Node: parent})
	}
	extra, err := nodeUpsertChangesTx(tx, op.Space, shifted, skip)
	if err != nil {
		return nil, err
	}
	changes = append(changes, extra...)
	return changes, nil
}

func opUpdateNode(tx *sql.Tx, op *Op, now time.Time) ([]Change, error) {
	if err := ValidateActor(op.Actor); err != nil {
		return nil, err
	}
	old, err := loadNodeTx(tx, op.Space, op.NodeID)
	if err != nil {
		return nil, err
	}
	if _, err := requireNodePermTx(tx, op.Space, old.ID, op.Actor, op.ActorAdmin, PermModify); err != nil {
		return nil, err
	}
	title, subtitle := old.Title, old.Subtitle
	if op.SetTitle {
		if err := validateTitle(op.Title); err != nil {
			return nil, err
		}
		title = op.Title
	}
	if op.SetSubtitle {
		if err := validateSubtitle(op.Subtitle); err != nil {
			return nil, err
		}
		subtitle = op.Subtitle
	}
	content := old.Content
	hasIndex := old.HasIndex
	nowN := now.UnixNano()
	if op.SetContent && op.Content != old.Content && !op.Content.IsZero() {
		if err := addBlobRef(tx, op.Content, op.ContentSize, op.ContentMediaType, op.ContentEncoding, nowN); err != nil {
			return nil, err
		}
	}
	if op.SetBookmark && op.Bookmark != nil {
		if err := validateBookmark(op.Bookmark); err != nil {
			return nil, err
		}
	}
	if op.SetContent {
		content = op.Content
	}
	if op.SetIndex {
		hasIndex = op.IndexText != ""
	}
	hasIndexInt := 0
	if hasIndex {
		hasIndexInt = 1
	}
	if _, err := tx.Exec(`UPDATE nodes SET title = ?, subtitle = ?, content_hash = ?, has_index_text = ?, updated_at = ?, updated_by = ? WHERE id = ?`,
		title, subtitle, sumBytes(content), hasIndexInt, nowN, op.Actor, old.ID[:]); err != nil {
		return nil, err
	}
	if op.SetContent && op.Content != old.Content {
		if err := decBlobRef(tx, old.Content); err != nil {
			return nil, err
		}
	}
	if op.SetBookmark {
		oldFavicon := Sum{}
		if old.Bookmark != nil {
			oldFavicon = old.Bookmark.Favicon
		}
		newFavicon := Sum{}
		if op.Bookmark != nil {
			newFavicon = op.Bookmark.Favicon
		}
		if oldFavicon != newFavicon && !newFavicon.IsZero() {
			if err := addBlobRef(tx, newFavicon, 0, faviconMedia(op.FaviconMedia), "", nowN); err != nil {
				return nil, err
			}
		}
		if _, err := tx.Exec(`DELETE FROM bookmarks WHERE node_id = ?`, old.ID[:]); err != nil {
			return nil, err
		}
		if op.Bookmark != nil {
			bm := *op.Bookmark
			bm.URL = strings.TrimSpace(bm.URL)
			if bm.CheckedAt.IsZero() {
				bm.CheckedAt = now
			}
			if err := upsertBookmarkTx(tx, old.ID, &bm); err != nil {
				return nil, err
			}
		}
		if oldFavicon != newFavicon {
			if err := decBlobRef(tx, oldFavicon); err != nil {
				return nil, err
			}
		}
	}
	loaded, err := loadNodeTx(tx, op.Space, op.NodeID)
	if err != nil {
		return nil, err
	}
	op.ResultNode = loaded
	return nodeChangesOfType("node.upsert", loaded), nil
}

func subtreeIDsTx(tx *sql.Tx, id uuid.UUID) ([]uuid.UUID, error) {
	rows, err := tx.Query(`WITH RECURSIVE sub(id) AS (
		SELECT id FROM nodes WHERE id = ?
		UNION ALL
		SELECT n.id FROM nodes n JOIN sub s ON n.parent_id = s.id
	) SELECT id FROM sub`, id[:])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		u, err := uuid.FromBytes(b)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func opMoveNode(tx *sql.Tx, op *Op, now time.Time) ([]Change, error) {
	if err := ValidateActor(op.Actor); err != nil {
		return nil, err
	}
	node, err := loadNodeTx(tx, op.Space, op.NodeID)
	if err != nil {
		return nil, err
	}
	newParent := op.Parent
	if newParent != uuid.Nil {
		if newParent == node.ID {
			return nil, fmt.Errorf("%w: cannot move under self", ErrCycle)
		}
		ids, err := subtreeIDsTx(tx, node.ID)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if id == newParent {
				return nil, fmt.Errorf("%w: cannot move under descendant", ErrCycle)
			}
		}
	}
	oldRoot := node.ID
	if node.Parent != uuid.Nil {
		oldRoot, err = rootOfNodeTx(tx, op.Space, node.ID)
		if err != nil {
			return nil, err
		}
	}
	var newRoot uuid.UUID
	if newParent != uuid.Nil {
		newRoot, err = rootOfNodeTx(tx, op.Space, newParent)
		if err != nil {
			return nil, err
		}
	}
	switch {
	case newParent == uuid.Nil && node.Parent == uuid.Nil:
		if err := requirePermTx(tx, oldRoot, op.Actor, op.ActorAdmin, PermModify); err != nil {
			return nil, err
		}
	case newParent == uuid.Nil:
		if err := requirePermTx(tx, oldRoot, op.Actor, op.ActorAdmin, PermAdmin); err != nil {
			return nil, err
		}
	case newRoot == oldRoot:
		if err := requirePermTx(tx, oldRoot, op.Actor, op.ActorAdmin, PermModify); err != nil {
			return nil, err
		}
	default:
		if err := requirePermTx(tx, oldRoot, op.Actor, op.ActorAdmin, PermAdmin); err != nil {
			return nil, err
		}
		if err := requirePermTx(tx, newRoot, op.Actor, op.ActorAdmin, PermModify); err != nil {
			return nil, err
		}
	}
	var maxDepth int
	err = tx.QueryRow(`WITH RECURSIVE sub(id) AS (
		SELECT id FROM nodes WHERE id = ?
		UNION ALL
		SELECT n.id FROM nodes n JOIN sub s ON n.parent_id = s.id
	) SELECT COALESCE(MAX(depth), 1) FROM nodes WHERE id IN (SELECT id FROM sub)`, node.ID[:]).Scan(&maxDepth)
	if err != nil {
		return nil, err
	}
	height := maxDepth - int(node.Depth)
	var newBase int
	if newParent == uuid.Nil {
		newBase = 1
		if node.Parent != uuid.Nil {
			roots, err := countRootsTx(tx, op.Space)
			if err != nil {
				return nil, err
			}
			if roots >= MaxRoots {
				return nil, fmt.Errorf("%w: root limit", ErrLimit)
			}
		}
	} else {
		parent, err := loadNodeTx(tx, op.Space, newParent)
		if err != nil {
			return nil, err
		}
		if parent.ID != node.Parent && parent.ChildCount >= MaxChildren {
			return nil, fmt.Errorf("%w: child limit", ErrLimit)
		}
		newBase = int(parent.Depth) + 1
	}
	if newBase+height > MaxDepth {
		return nil, fmt.Errorf("%w: depth limit", ErrLimit)
	}

	sameParent := node.Parent == newParent
	var targetCount int
	if newParent == uuid.Nil {
		targetCount, err = countRootsTx(tx, op.Space)
		if err != nil {
			return nil, err
		}
		if sameParent {
			targetCount--
		}
	} else {
		var cc int
		if err := tx.QueryRow(`SELECT child_count FROM nodes WHERE id = ?`, newParent[:]).Scan(&cc); err != nil {
			return nil, err
		}
		targetCount = cc
		if sameParent {
			targetCount--
		}
	}
	if targetCount < 0 {
		targetCount = 0
	}
	finalPos := targetCount + 1
	if op.Pos != 0 {
		if int(op.Pos) > targetCount+1 || int(op.Pos) < 1 {
			return nil, fmt.Errorf("%w: position out of range", ErrValidation)
		}
		finalPos = int(op.Pos)
	}
	// Park the node at pos 0 (writer-internal transient slot) so sibling
	// shifts never collide with the unique index.
	if _, err := tx.Exec(`UPDATE nodes SET pos = 0, parent_id = ?, depth = ? WHERE id = ?`,
		uuidPtrArg(newParent), newBase, node.ID[:]); err != nil {
		return nil, err
	}
	oldParent := node.Parent
	removedShifted, err := shiftRemoveTx(tx, op.Space, oldParent, int(node.Pos))
	if err != nil {
		return nil, err
	}
	if !sameParent {
		if oldParent != uuid.Nil {
			if _, err := tx.Exec(`UPDATE nodes SET child_count = child_count - 1 WHERE id = ?`, oldParent[:]); err != nil {
				return nil, err
			}
		}
		if newParent != uuid.Nil {
			if _, err := tx.Exec(`UPDATE nodes SET child_count = child_count + 1 WHERE id = ?`, newParent[:]); err != nil {
				return nil, err
			}
		}
	}
	insertedShifted, err := shiftInsertTx(tx, op.Space, newParent, finalPos)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE nodes SET pos = ? WHERE id = ?`, finalPos, node.ID[:]); err != nil {
		return nil, err
	}
	delta := newBase - int(node.Depth)
	if delta != 0 {
		if _, err := tx.Exec(`WITH RECURSIVE sub(id) AS (
			SELECT id FROM nodes WHERE parent_id = ?
			UNION ALL
			SELECT n.id FROM nodes n JOIN sub s ON n.parent_id = s.id
		) UPDATE nodes SET depth = depth + ? WHERE id IN (SELECT id FROM sub)`, node.ID[:], delta); err != nil {
			return nil, err
		}
	}
	if newParent == uuid.Nil && node.Parent != uuid.Nil {
		entries, err := loadNodeACLTx(tx, oldRoot)
		if err != nil {
			return nil, err
		}
		if len(entries) == 0 {
			var creator string
			if err := tx.QueryRow(`SELECT created_by FROM nodes WHERE id = ?`, oldRoot[:]).Scan(&creator); err != nil {
				return nil, err
			}
			if err := insertDefaultACLTx(tx, node.ID, creator, now); err != nil {
				return nil, err
			}
		} else {
			for _, e := range entries {
				if err := insertACLRowTx(tx, node.ID, e.Principal, e.Permission, e.GrantedBy, now); err != nil {
					return nil, err
				}
			}
		}
	}
	if newParent != uuid.Nil && node.Parent == uuid.Nil {
		if _, err := tx.Exec(`DELETE FROM node_acl WHERE node_id = ?`, node.ID[:]); err != nil {
			return nil, err
		}
	}
	ids, err := subtreeIDsTx(tx, node.ID)
	if err != nil {
		return nil, err
	}
	changes := make([]Change, 0, len(ids))
	skip := map[uuid.UUID]bool{}
	for _, id := range ids {
		n, err := loadNodeTx(tx, op.Space, id)
		if err != nil {
			return nil, err
		}
		skip[id] = true
		if id == node.ID {
			op.ResultNode = n
		}
		changes = append(changes, Change{Type: "node.upsert", Node: n})
	}
	var extraIDs []uuid.UUID
	if !sameParent {
		if oldParent != uuid.Nil {
			extraIDs = append(extraIDs, oldParent)
		}
		if newParent != uuid.Nil {
			extraIDs = append(extraIDs, newParent)
		}
	}
	extraIDs = append(extraIDs, removedShifted...)
	extraIDs = append(extraIDs, insertedShifted...)
	extra, err := nodeUpsertChangesTx(tx, op.Space, extraIDs, skip)
	if err != nil {
		return nil, err
	}
	changes = append(changes, extra...)
	return changes, nil
}

func encodeTrashPayload(p trashPayload) ([]byte, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	w, err := zstd.NewWriter(&buf, zstd.WithEncoderLevel(zstd.SpeedUltraCompression))
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(raw); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decodeTrashPayload(b []byte) (trashPayload, error) {
	var p trashPayload
	r, err := zstd.NewReader(bytes.NewReader(b))
	if err != nil {
		return p, err
	}
	defer r.Close()
	raw, err := r.DecodeAll(b, nil)
	if err != nil {
		return p, err
	}
	err = json.Unmarshal(raw, &p)
	return p, err
}

func opDeleteNode(tx *sql.Tx, op *Op, now time.Time) ([]Change, error) {
	if err := ValidateActor(op.Actor); err != nil {
		return nil, err
	}
	node, err := loadNodeTx(tx, op.Space, op.NodeID)
	if err != nil {
		return nil, err
	}
	governingRoot, err := requireNodePermTx(tx, op.Space, node.ID, op.Actor, op.ActorAdmin, PermAdmin)
	if err != nil {
		return nil, err
	}
	var governingCreator string
	if err := tx.QueryRow(`SELECT created_by FROM nodes WHERE id = ?`, governingRoot[:]).Scan(&governingCreator); err != nil {
		return nil, err
	}
	governingACL, err := loadNodeACLTx(tx, governingRoot)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`WITH RECURSIVE sub(id) AS (
		SELECT id FROM nodes WHERE id = ?
		UNION ALL
		SELECT n.id FROM nodes n JOIN sub s ON n.parent_id = s.id
	) SELECT id, parent_id, pos, depth, child_count, kind, title, subtitle, content_hash, has_index_text,
		created_at, created_by, updated_at, updated_by
		FROM nodes WHERE id IN (SELECT id FROM sub) ORDER BY depth ASC, pos ASC`, node.ID[:])
	if err != nil {
		return nil, err
	}
	var nodes []trashNode
	for rows.Next() {
		var idB, parentB, contentB []byte
		var pos, depth, cc, kind, hasIndex int
		var title, subtitle, createdBy, updatedBy string
		var createdAt, updatedAt int64
		if err := rows.Scan(&idB, &parentB, &pos, &depth, &cc, &kind, &title, &subtitle, &contentB, &hasIndex,
			&createdAt, &createdBy, &updatedAt, &updatedBy); err != nil {
			rows.Close()
			return nil, err
		}
		id, err := uuid.FromBytes(idB)
		if err != nil {
			rows.Close()
			return nil, err
		}
		var parent uuid.UUID
		if len(parentB) > 0 {
			parent, _ = uuid.FromBytes(parentB)
		}
		tn := trashNode{
			ID: id, Parent: parent, Pos: uint16(pos), Depth: uint16(depth), ChildCount: uint16(cc),
			Kind: Kind(kind), Title: title, Subtitle: subtitle, Content: sumFromBytes(contentB),
			HasIndex:  hasIndex != 0,
			CreatedAt: time.Unix(0, createdAt).UTC(), CreatedBy: createdBy,
			UpdatedAt: time.Unix(0, updatedAt).UTC(), UpdatedBy: updatedBy,
		}
		bm, err := getBookmarkTx(tx, id)
		if err != nil {
			rows.Close()
			return nil, err
		}
		tn.Bookmark = bm
		nodes = append(nodes, tn)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(nodes) == 0 {
		return nil, ErrNotFound
	}
	payload, err := encodeTrashPayload(trashPayload{RootID: node.ID, RootCreatedBy: governingCreator, ACL: governingACL, Nodes: nodes})
	if err != nil {
		return nil, err
	}
	trashID, err := uuid.NewRandom()
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`INSERT INTO trash(id, space_id, parent_id, pos, deleted_at, deleted_by, payload) VALUES(?,?,?,?,?,?,?)`,
		trashID[:], op.Space[:], uuidPtrArg(node.Parent), node.Pos, now.UnixNano(), op.Actor, payload); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM nodes WHERE id = ?`, node.ID[:]); err != nil {
		return nil, err
	}
	shifted, err := shiftRemoveTx(tx, op.Space, node.Parent, int(node.Pos))
	if err != nil {
		return nil, err
	}
	if node.Parent != uuid.Nil {
		if _, err := tx.Exec(`UPDATE nodes SET child_count = child_count - 1 WHERE id = ?`, node.Parent[:]); err != nil {
			return nil, err
		}
	}
	op.ResultTrashID = trashID
	op.ResultTrashItem = &TrashItem{
		ID: trashID, Space: op.Space, Parent: node.Parent, Pos: node.Pos, DeletedAt: now, DeletedBy: op.Actor,
		SubtreeCount: len(nodes), RootTitle: node.Title, RootKind: node.Kind,
	}
	deletedIDs := make([]uuid.UUID, 0, len(nodes))
	skip := map[uuid.UUID]bool{}
	for _, tn := range nodes {
		skip[tn.ID] = true
		deletedIDs = append(deletedIDs, tn.ID)
	}
	changes := []Change{{Type: "node.delete", Node: node, NodeID: node.ID, ParentID: node.Parent, TrashID: trashID, SubtreeCount: len(nodes), DeletedIDs: deletedIDs}}
	var extraIDs []uuid.UUID
	if node.Parent != uuid.Nil {
		extraIDs = append(extraIDs, node.Parent)
	}
	extraIDs = append(extraIDs, shifted...)
	extra, err := nodeUpsertChangesTx(tx, op.Space, extraIDs, skip)
	if err != nil {
		return nil, err
	}
	changes = append(changes, extra...)
	return changes, nil
}

func opRestoreTrash(tx *sql.Tx, op *Op, now time.Time) ([]Change, error) {
	if err := ValidateActor(op.Actor); err != nil {
		return nil, err
	}
	var spaceB, parentB, payload []byte
	var pos int
	var deletedAt int64
	var deletedBy string
	err := tx.QueryRow(`SELECT space_id, parent_id, pos, deleted_at, deleted_by, payload FROM trash WHERE id = ? AND space_id = ?`,
		op.TrashID[:], op.Space[:]).Scan(&spaceB, &parentB, &pos, &deletedAt, &deletedBy, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = spaceB
	_ = deletedAt
	_ = deletedBy
	p, err := decodeTrashPayload(payload)
	if err != nil {
		return nil, fmt.Errorf("decode trash payload: %w", err)
	}
	if len(p.Nodes) == 0 {
		return nil, fmt.Errorf("%w: empty trash payload", ErrValidation)
	}
	var root *trashNode
	for i := range p.Nodes {
		if p.Nodes[i].ID == p.RootID {
			root = &p.Nodes[i]
			break
		}
	}
	if root == nil {
		root = &p.Nodes[0]
	}
	aclCreator := p.RootCreatedBy
	if aclCreator == "" {
		aclCreator = root.CreatedBy
	}
	if op.Actor != "system" && !op.ActorAdmin {
		perm, err := evalEntriesTx(tx, p.ACL, aclCreator, op.Actor, false)
		if err != nil {
			return nil, err
		}
		if perm < PermAdmin {
			return nil, fmt.Errorf("%w: admin required", ErrForbidden)
		}
	}
	targetParent := root.Parent
	if op.UseTargetParent {
		targetParent = op.TargetParent
	} else {
		if _, err := loadNodeTx(tx, op.Space, targetParent); errors.Is(err, ErrNotFound) {
			targetParent = uuid.Nil
		} else if err != nil {
			return nil, err
		}
	}
	var targetNode *Node
	var newBase, targetCount int
	if targetParent == uuid.Nil {
		newBase = 1
		targetCount, err = countRootsTx(tx, op.Space)
		if err != nil {
			return nil, err
		}
		if targetCount >= MaxRoots {
			return nil, fmt.Errorf("%w: root limit", ErrLimit)
		}
	} else {
		targetNode, err = loadNodeTx(tx, op.Space, targetParent)
		if err != nil {
			return nil, err
		}
		targetRoot, err := rootOfNodeTx(tx, op.Space, targetParent)
		if err != nil {
			return nil, err
		}
		if err := requirePermTx(tx, targetRoot, op.Actor, op.ActorAdmin, PermAdmin); err != nil {
			return nil, err
		}
		if targetNode.ChildCount >= MaxChildren {
			return nil, fmt.Errorf("%w: child limit", ErrLimit)
		}
		newBase = int(targetNode.Depth) + 1
		targetCount = int(targetNode.ChildCount)
	}
	var maxOrig uint16
	for _, n := range p.Nodes {
		if n.Depth > maxOrig {
			maxOrig = n.Depth
		}
	}
	if newBase+int(maxOrig-root.Depth) > MaxDepth {
		return nil, fmt.Errorf("%w: depth limit", ErrLimit)
	}
	finalPos := targetCount + 1
	if op.TargetPos != 0 {
		if int(op.TargetPos) > targetCount+1 {
			return nil, fmt.Errorf("%w: position out of range", ErrValidation)
		}
		finalPos = int(op.TargetPos)
	}
	for _, n := range p.Nodes {
		var one int
		err := tx.QueryRow(`SELECT 1 FROM nodes WHERE id = ?`, n.ID[:]).Scan(&one)
		if err == nil {
			return nil, fmt.Errorf("%w: node already exists", ErrConflict)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	shifted, err := shiftInsertTx(tx, op.Space, targetParent, finalPos)
	if err != nil {
		return nil, err
	}
	sorted := append([]trashNode(nil), p.Nodes...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Depth != sorted[j].Depth {
			return sorted[i].Depth < sorted[j].Depth
		}
		return sorted[i].Pos < sorted[j].Pos
	})
	var restored []*Node
	for i := range sorted {
		tn := sorted[i]
		parent := tn.Parent
		nodePos := tn.Pos
		if tn.ID == root.ID {
			parent = targetParent
			nodePos = uint16(finalPos)
		}
		depth := newBase + int(tn.Depth) - int(root.Depth)
		n := &Node{
			ID: tn.ID, Space: op.Space, Parent: parent, Pos: nodePos, Depth: uint16(depth),
			ChildCount: tn.ChildCount, Kind: tn.Kind, Title: tn.Title, Subtitle: tn.Subtitle,
			Content: tn.Content, HasIndex: tn.HasIndex, CreatedAt: tn.CreatedAt, UpdatedAt: tn.UpdatedAt,
			CreatedBy: tn.CreatedBy, UpdatedBy: tn.UpdatedBy,
		}
		if err := insertNodeTx(tx, n); err != nil {
			return nil, err
		}
		if tn.Bookmark != nil {
			if err := upsertBookmarkTx(tx, tn.ID, tn.Bookmark); err != nil {
				return nil, err
			}
		}
		restored = append(restored, n)
	}
	if targetParent != uuid.Nil {
		if _, err := tx.Exec(`UPDATE nodes SET child_count = child_count + 1 WHERE id = ?`, targetParent[:]); err != nil {
			return nil, err
		}
	} else if p.ACL == nil {
		if err := insertDefaultACLTx(tx, root.ID, aclCreator, now); err != nil {
			return nil, err
		}
	} else {
		entries, nerr := NormalizeACL(p.ACL)
		if nerr != nil {
			return nil, nerr
		}
		for _, e := range entries {
			if err := insertACLRowTx(tx, root.ID, e.Principal, e.Permission, op.Actor, now); err != nil {
				return nil, err
			}
		}
	}
	if _, err := tx.Exec(`DELETE FROM trash WHERE id = ?`, op.TrashID[:]); err != nil {
		return nil, err
	}
	var out []Change
	var rootNode *Node
	skip := map[uuid.UUID]bool{}
	for _, rn := range restored {
		loaded, err := loadNodeTx(tx, op.Space, rn.ID)
		if err != nil {
			return nil, err
		}
		skip[loaded.ID] = true
		op.ResultNodes = append(op.ResultNodes, loaded)
		if loaded.ID == root.ID {
			rootNode = loaded
		}
		out = append(out, Change{Type: "node.upsert", Node: loaded})
	}
	var extraIDs []uuid.UUID
	if targetParent != uuid.Nil {
		extraIDs = append(extraIDs, targetParent)
	}
	extraIDs = append(extraIDs, shifted...)
	extra, err := nodeUpsertChangesTx(tx, op.Space, extraIDs, skip)
	if err != nil {
		return nil, err
	}
	out = append(out, extra...)
	if rootNode == nil {
		rootNode = op.ResultNodes[0]
	}
	op.ResultNode = rootNode
	out = append(out, Change{Type: "trash.restore", Node: rootNode, TrashID: op.TrashID, SubtreeCount: len(restored)})
	return out, nil
}

func trashPayloadByIDTx(tx *sql.Tx, id uuid.UUID) (trashPayload, error) {
	var payload []byte
	err := tx.QueryRow(`SELECT payload FROM trash WHERE id = ?`, id[:]).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return trashPayload{}, nil
	}
	if err != nil {
		return trashPayload{}, err
	}
	p, err := decodeTrashPayload(payload)
	if err != nil {
		return trashPayload{}, err
	}
	return p, nil
}

func purgeTrashRowTx(tx *sql.Tx, id uuid.UUID) (int, error) {
	var payload []byte
	err := tx.QueryRow(`SELECT payload FROM trash WHERE id = ?`, id[:]).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	p, err := decodeTrashPayload(payload)
	if err != nil {
		return 0, err
	}
	for _, n := range p.Nodes {
		if err := decBlobRef(tx, n.Content); err != nil {
			return 0, err
		}
		if n.Bookmark != nil {
			if err := decBlobRef(tx, n.Bookmark.Favicon); err != nil {
				return 0, err
			}
		}
	}
	if _, err := tx.Exec(`DELETE FROM trash WHERE id = ?`, id[:]); err != nil {
		return 0, err
	}
	return len(p.Nodes), nil
}

func opPurgeTrash(tx *sql.Tx, op *Op, now time.Time) ([]Change, error) {
	var ids []uuid.UUID
	if op.TrashID != uuid.Nil {
		var one int
		err := tx.QueryRow(`SELECT 1 FROM trash WHERE id = ? AND space_id = ?`, op.TrashID[:], op.Space[:]).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		ids = []uuid.UUID{op.TrashID}
	} else {
		rows, err := tx.Query(`SELECT id FROM trash WHERE space_id = ?`, op.Space[:])
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var b []byte
			if err := rows.Scan(&b); err != nil {
				rows.Close()
				return nil, err
			}
			u, err := uuid.FromBytes(b)
			if err != nil {
				rows.Close()
				return nil, err
			}
			ids = append(ids, u)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	if op.Actor != "system" && !op.ActorAdmin {
		for _, id := range ids {
			payload, err := trashPayloadByIDTx(tx, id)
			if err != nil {
				return nil, err
			}
			creator := payload.RootCreatedBy
			if creator == "" {
				for i := range payload.Nodes {
					if payload.Nodes[i].ID == payload.RootID {
						creator = payload.Nodes[i].CreatedBy
						break
					}
				}
			}
			if creator == "" && len(payload.Nodes) > 0 {
				creator = payload.Nodes[0].CreatedBy
			}
			perm, err := evalEntriesTx(tx, payload.ACL, creator, op.Actor, false)
			if err != nil {
				return nil, err
			}
			if perm < PermAdmin {
				return nil, fmt.Errorf("%w: admin required", ErrForbidden)
			}
		}
	}
	total := 0
	for _, id := range ids {
		cnt, err := purgeTrashRowTx(tx, id)
		if err != nil {
			return nil, err
		}
		total += cnt
	}
	op.ResultCount = len(ids)
	return []Change{{Type: "trash.purge", TrashID: op.TrashID, SubtreeCount: total}}, nil
}

func validateSpaceName(name string) error {
	n := utf8.RuneCountInString(name)
	if n < 1 || n > 128 {
		return fmt.Errorf("%w: space name length 1..128", ErrValidation)
	}
	return nil
}

func opCreateSpace(tx *sql.Tx, op *Op, now time.Time) ([]Change, error) {
	if err := ValidateActor(op.Actor); err != nil {
		return nil, err
	}
	if err := validateSpaceName(op.Name); err != nil {
		return nil, err
	}
	id := op.SpaceID
	if id == uuid.Nil {
		var err error
		id, err = uuid.NewRandom()
		if err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(`INSERT INTO spaces(id, name, created_at, created_by) VALUES(?,?,?,?)`,
		id[:], op.Name, now.UnixNano(), op.Actor); err != nil {
		return nil, err
	}
	sp, err := getSpaceTx(tx, id)
	if err != nil {
		return nil, err
	}
	op.ResultSpace = sp
	return []Change{{Type: "space.rename", Space: sp}}, nil
}

func opRenameSpace(tx *sql.Tx, op *Op, now time.Time) ([]Change, error) {
	if err := ValidateActor(op.Actor); err != nil {
		return nil, err
	}
	if err := validateSpaceName(op.Name); err != nil {
		return nil, err
	}
	res, err := tx.Exec(`UPDATE spaces SET name = ? WHERE id = ?`, op.Name, op.Space[:])
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	sp, err := getSpaceTx(tx, op.Space)
	if err != nil {
		return nil, err
	}
	op.ResultSpace = sp
	return []Change{{Type: "space.rename", Space: sp}}, nil
}

func (s *Store) ListTrash(ctx context.Context, space uuid.UUID) ([]*TrashItem, error) {
	rows, err := s.readerDB.QueryContext(ctx, `SELECT id, parent_id, pos, deleted_at, deleted_by, payload FROM trash WHERE space_id = ? ORDER BY deleted_at DESC`, space[:])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*TrashItem
	for rows.Next() {
		var idB, parentB, payload []byte
		var pos int
		var deletedAt int64
		var deletedBy string
		if err := rows.Scan(&idB, &parentB, &pos, &deletedAt, &deletedBy, &payload); err != nil {
			return nil, err
		}
		id, err := uuid.FromBytes(idB)
		if err != nil {
			return nil, err
		}
		var parent uuid.UUID
		if len(parentB) > 0 {
			parent, _ = uuid.FromBytes(parentB)
		}
		item := &TrashItem{ID: id, Space: space, Parent: parent, Pos: uint16(pos), DeletedAt: time.Unix(0, deletedAt).UTC(), DeletedBy: deletedBy}
		if p, err := decodeTrashPayload(payload); err == nil && len(p.Nodes) > 0 {
			item.SubtreeCount = len(p.Nodes)
			item.ACL = p.ACL
			item.RootCreatedBy = p.RootCreatedBy
			for _, n := range p.Nodes {
				if n.ID == p.RootID {
					item.RootTitle = n.Title
					item.RootKind = n.Kind
					if item.RootCreatedBy == "" {
						item.RootCreatedBy = n.CreatedBy
					}
					break
				}
			}
			if item.RootTitle == "" {
				item.RootTitle = p.Nodes[0].Title
				item.RootKind = p.Nodes[0].Kind
				if item.RootCreatedBy == "" {
					item.RootCreatedBy = p.Nodes[0].CreatedBy
				}
			}
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) TrashPayload(ctx context.Context, space, trashID uuid.UUID) (*trashPayload, error) {
	var payload []byte
	err := s.readerDB.QueryRowContext(ctx, `SELECT payload FROM trash WHERE id = ? AND space_id = ?`, trashID[:], space[:]).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p, err := decodeTrashPayload(payload)
	if err != nil {
		return nil, err
	}
	return &p, nil
}
