package server

import (
	"github.com/google/uuid"

	"paepcke.de/mindstore/internal/realtime"
	"paepcke.de/mindstore/internal/store"
)

// WirePublisher forwards committed store changes to the per-space SSE hubs.
func WirePublisher(st *store.Store, hubs *realtime.Manager) {
	st.SetPublisher(func(space uuid.UUID, changes []store.Change) {
		hub := hubs.Hub(space)
		img := st.Image(space)
		rootOf := func(n *store.Node) uuid.UUID {
			if n == nil {
				return uuid.Nil
			}
			if img != nil {
				if root := img.RootOf(n.ID); root != uuid.Nil {
					return root
				}
			}
			if n.Parent == uuid.Nil {
				return n.ID
			}
			if img != nil {
				if root := img.RootOf(n.Parent); root != uuid.Nil {
					return root
				}
			}
			return uuid.Nil
		}
		for _, ch := range changes {
			switch ch.Type {
			case "node.upsert":
				if ch.Node != nil {
					hub.PublishRoot(rootOf(ch.Node), "node.upsert", ch.Node)
				}
			case "node.delete":
				root := uuid.Nil
				if ch.Node != nil {
					root = rootOf(ch.Node)
				}
				hub.PublishRoot(root, "node.delete", map[string]any{
					"id": ch.NodeID, "parent_id": ch.ParentID, "trash_id": ch.TrashID, "subtree_count": ch.SubtreeCount,
				})
			case "acl.changed":
				hub.Publish("acl.changed", map[string]any{"root_id": ch.NodeID})
			case "space.rename":
				if ch.Space != nil {
					hub.Publish("space.rename", ch.Space)
				}
			case "trash.restore":
				hub.PublishRoot(rootOf(ch.Node), "trash.restore", map[string]any{
					"trash_id": ch.TrashID, "node_id": ch.Node.ID, "subtree_count": ch.SubtreeCount,
				})
			case "trash.purge":
				hub.Publish("trash.purge", map[string]any{
					"trash_id": ch.TrashID, "subtree_count": ch.SubtreeCount,
				})
			}
		}
	})
}
