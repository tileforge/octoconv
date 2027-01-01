//go:build integration

package workerproto

import (
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/convert"
)

func TestProtocolBacklogByQueue(t *testing.T) {
	pool := testPool(t)
	repo := NewRepo(pool)
	snapshot := func() map[string]QueueCounts {
		t.Helper()
		counts, err := repo.ProtocolBacklog(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(counts) != len(convert.AllEngines())+2 {
			t.Fatalf("unexpected queue labels: %+v", counts)
		}
		return counts
	}
	before := snapshot()
	queued := insertPullJob(t, pool, pullJob{})
	active := insertPullJob(t, pool, pullJob{status: "active"})
	retry := insertPullJob(t, pool, pullJob{})
	paused := insertPullJob(t, pool, pullJob{})
	expired := insertPullJob(t, pool, pullJob{})
	insertPullJob(t, pool, pullJob{owner: "legacy"})
	insertPullJob(t, pool, pullJob{capability: ImagePDFCapability})
	change := func(id uuid.UUID, assignment string) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), "UPDATE jobs SET "+assignment+" WHERE id = $1", id); err != nil {
			t.Fatal(err)
		}
	}
	doc := insertPullJob(t, pool, pullJob{capability: DocParseCapability})
	change(doc, "engine = 'document'")
	change(queued, "engine = 'archive'")
	change(active, "engine = 'cad'")
	change(retry, "not_before = now() + interval '1 minute'")
	change(paused, "queue_paused = true")
	change(expired, "protocol_deadline = now() - interval '10 seconds'")
	after := snapshot()
	deltas := map[string]QueueCounts{
		"archive":  {Pending: 1},
		"cad":      {Active: 1},
		"image":    {Retry: 1},
		"imagepdf": {Pending: 1},
		"docparse": {Pending: 1},
	}
	for name, earlier := range before {
		now := after[name]
		diff := QueueCounts{Pending: now.Pending - earlier.Pending, Active: now.Active - earlier.Active, Retry: now.Retry - earlier.Retry}
		if diff != deltas[name] {
			t.Errorf("queue %q: got delta %+v, want %+v", name, diff, deltas[name])
		}
	}
}

func TestProtocolRevokeReportsOnlyExhaustion(t *testing.T) {
	events := make(recordedOutcomes, 4)
	env := observedChain(t, 4, events.observe)
	oneAssignment(t, env.sessions[0])
	if _, err := env.pool.Exec(t.Context(), "UPDATE jobs SET protocol_deadline=now()-interval '1 second' WHERE id=$1", env.jobID); err != nil {
		t.Fatal(err)
	}
	if err := env.repo.RevokeWorker(t.Context(), env.workers[0]); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || (<-events).status != "failed" {
		t.Fatal("revocation of an exhausted job should report failure once")
	}
}
