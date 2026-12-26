package store

import (
	"context"
	"database/sql"
	"sort"
	"time"

	"github.com/google/uuid"
)

type Image struct {
	Space     uuid.UUID
	Nodes     map[uuid.UUID]*Node
	Children  map[uuid.UUID][]*Node
	Roots     []*Node
	Bookmarks map[uuid.UUID]*Bookmark
	ACL       map[uuid.UUID][]ACLEntry
}

func loadImage(ctx context.Context, db *sql.DB, space uuid.UUID) (*Image, error) {
	bookmarks := map[uuid.UUID]*Bookmark{}
	brows, err := db.QueryContext(ctx, `SELECT b.node_id, b.url, b.checked_at, b.favicon_hash
		FROM bookmarks b JOIN nodes n ON n.id = b.node_id WHERE n.space_id = ?`, space[:])
	if err != nil {
		return nil, err
	}
	for brows.Next() {
		var nid, fav []byte
		var url string
		var checked int64
		if err := brows.Scan(&nid, &url, &checked, &fav); err != nil {
			brows.Close()
			return nil, err
		}
		uid, err := uuid.FromBytes(nid)
		if err != nil {
			brows.Close()
			return nil, err
		}
		bookmarks[uid] = &Bookmark{URL: url, CheckedAt: time.Unix(0, checked).UTC(), Favicon: sumFromBytes(fav)}
	}
	if err := brows.Err(); err != nil {
		brows.Close()
		return nil, err
	}
	brows.Close()

	img := &Image{
		Space:     space,
		Nodes:     map[uuid.UUID]*Node{},
		Children:  map[uuid.UUID][]*Node{},
		Bookmarks: bookmarks,
		ACL:       map[uuid.UUID][]ACLEntry{},
	}
	aclRows, err := db.QueryContext(ctx, `SELECT a.node_id, a.principal, a.permission, a.granted_by, a.granted_at
		FROM node_acl a JOIN nodes n ON n.id = a.node_id WHERE n.space_id = ? AND n.parent_id IS NULL
		ORDER BY a.node_id, a.principal`, space[:])
	if err != nil {
		return nil, err
	}
	for aclRows.Next() {
		var idB []byte
		var principal, grantedBy string
		var perm int
		var grantedAt int64
		if err := aclRows.Scan(&idB, &principal, &perm, &grantedBy, &grantedAt); err != nil {
			aclRows.Close()
			return nil, err
		}
		id, err := uuid.FromBytes(idB)
		if err != nil {
			aclRows.Close()
			return nil, err
		}
		img.ACL[id] = append(img.ACL[id], ACLEntry{
			NodeID: id, Principal: principal, Permission: Permission(perm),
			GrantedBy: grantedBy, GrantedAt: time.Unix(0, grantedAt).UTC(),
		})
	}
	if err := aclRows.Err(); err != nil {
		aclRows.Close()
		return nil, err
	}
	aclRows.Close()
	rows, err := db.QueryContext(ctx, `SELECT id, space_id, parent_id, pos, depth, child_count, kind, title, subtitle,
		content_hash, has_index_text, created_at, created_by, updated_at, updated_by FROM nodes WHERE space_id = ? ORDER BY depth ASC, pos ASC`, space[:])
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var idB, spaceB, parentB, contentB []byte
		var pos, depth, childCount, kind, hasIndex int
		var title, subtitle, createdBy, updatedBy string
		var createdAt, updatedAt int64
		if err := rows.Scan(&idB, &spaceB, &parentB, &pos, &depth, &childCount, &kind, &title, &subtitle,
			&contentB, &hasIndex, &createdAt, &createdBy, &updatedAt, &updatedBy); err != nil {
			rows.Close()
			return nil, err
		}
		id, err := uuid.FromBytes(idB)
		if err != nil {
			rows.Close()
			return nil, err
		}
		sp, err := uuid.FromBytes(spaceB)
		if err != nil {
			rows.Close()
			return nil, err
		}
		var parent uuid.UUID
		if len(parentB) > 0 {
			parent, err = uuid.FromBytes(parentB)
			if err != nil {
				rows.Close()
				return nil, err
			}
		}
		n := &Node{
			ID: id, Space: sp, Parent: parent, Pos: uint16(pos), Depth: uint16(depth),
			ChildCount: uint16(childCount), Kind: Kind(kind), Title: title, Subtitle: subtitle,
			Content: sumFromBytes(contentB), HasIndex: hasIndex != 0, Bookmark: bookmarks[id],
			CreatedAt: time.Unix(0, createdAt).UTC(), CreatedBy: createdBy,
			UpdatedAt: time.Unix(0, updatedAt).UTC(), UpdatedBy: updatedBy,
		}
		img.Nodes[id] = n
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	for _, n := range img.Nodes {
		if n.Parent == uuid.Nil {
			img.Roots = append(img.Roots, n)
		} else {
			img.Children[n.Parent] = append(img.Children[n.Parent], n)
		}
	}
	sort.Slice(img.Roots, func(i, j int) bool { return img.Roots[i].Pos < img.Roots[j].Pos })
	for _, list := range img.Children {
		sort.Slice(list, func(i, j int) bool { return list[i].Pos < list[j].Pos })
	}
	return img, nil
}

func (im *Image) Node(id uuid.UUID) (*Node, bool) {
	if im == nil {
		return nil, false
	}
	n, ok := im.Nodes[id]
	return n, ok
}

// RootOf returns the root ancestor of id, or uuid.Nil when id is unknown.
func (im *Image) RootOf(id uuid.UUID) uuid.UUID {
	if im == nil {
		return uuid.Nil
	}
	n, ok := im.Nodes[id]
	if !ok {
		return uuid.Nil
	}
	for i := 0; i < MaxDepth && n != nil; i++ {
		if n.Parent == uuid.Nil {
			return n.ID
		}
		parent, ok := im.Nodes[n.Parent]
		if !ok {
			return uuid.Nil
		}
		n = parent
	}
	return uuid.Nil
}

func (im *Image) Kids(parent uuid.UUID) []*Node {
	if im == nil {
		return nil
	}
	if parent == uuid.Nil {
		return im.Roots
	}
	return im.Children[parent]
}

// Ancestors returns nodes from root down to the parent of id.
func (im *Image) Ancestors(id uuid.UUID) []*Node {
	if im == nil {
		return nil
	}
	n, ok := im.Nodes[id]
	if !ok {
		return nil
	}
	var out []*Node
	for p := n.Parent; p != uuid.Nil; {
		pn, ok := im.Nodes[p]
		if !ok {
			break
		}
		out = append(out, pn)
		p = pn.Parent
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func (im *Image) SubtreeIDs(id uuid.UUID) []uuid.UUID {
	if im == nil {
		return nil
	}
	var out []uuid.UUID
	var walk func(uuid.UUID)
	walk = func(cur uuid.UUID) {
		out = append(out, cur)
		for _, c := range im.Children[cur] {
			walk(c.ID)
		}
	}
	if _, ok := im.Nodes[id]; ok {
		walk(id)
	}
	return out
}

func (im *Image) SubtreeCount(id uuid.UUID) int { return len(im.SubtreeIDs(id)) }

// Ordered returns all nodes depth-first, roots and siblings in pos order.
func (im *Image) Ordered() []*Node {
	if im == nil {
		return nil
	}
	out := make([]*Node, 0, len(im.Nodes))
	var walk func(*Node)
	walk = func(n *Node) {
		out = append(out, n)
		for _, c := range im.Children[n.ID] {
			walk(c)
		}
	}
	for _, r := range im.Roots {
		walk(r)
	}
	return out
}
