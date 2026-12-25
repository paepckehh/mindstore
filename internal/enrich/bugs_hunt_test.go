package enrich

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestEnrichQueueDoesNotDropBurst(t *testing.T) {
	t.Parallel()
	svc := New(nil, nil, nil, true)
	const n = 2000
	ids := make(map[uuid.UUID]bool, n)
	for i := 0; i < n; i++ {
		id := uuid.New()
		ids[id] = true
		svc.enqueue(task{space: uuid.New(), nodeID: id})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := 0; i < n; i++ {
		task, ok := svc.next(ctx)
		if !ok {
			t.Fatalf("queue stopped after %d of %d tasks", i, n)
		}
		if !ids[task.nodeID] {
			t.Fatalf("unexpected task %s", task.nodeID)
		}
		delete(ids, task.nodeID)
	}
	if len(ids) != 0 {
		t.Fatalf("dropped %d tasks", len(ids))
	}
}
