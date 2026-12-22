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
		for _, ch := range changes {
			switch ch.Type {
			case "node.upsert":
				if ch.Node != nil {
					hub.Publish("node.upsert", ch.Node)
				}
			case "node.delete":
				hub.Publish("node.delete", map[string]any{
					"id": ch.NodeID, "parent_id": ch.ParentID, "trash_id": ch.TrashID, "subtree_count": ch.SubtreeCount,
				})
			case "space.rename":
				if ch.Space != nil {
					hub.Publish("space.rename", ch.Space)
				}
			case "trash.restore":
				hub.Publish("trash.restore", map[string]any{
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
