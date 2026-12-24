//go:build integration

package workerproto

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestOperatorQueueDispatchOrder(t *testing.T) {
	ln := startConfiguredWorkerListener(t, func(*Handler) {})
	live := ln.hello(t, readPositiveFixture(t, "manifest-image.json"))
	ctx := t.Context()
	base := time.Now().Add(-time.Minute)
	// These jobs sort ahead of the first eligible high priority job.
	expiring := insertPullJob(t, ln.pool, pullJob{createdAt: base})
	if _, err := ln.pool.Exec(ctx, `UPDATE jobs SET priority=1,protocol_deadline=now()+interval '4 seconds' WHERE id=$1`, expiring); err != nil {
		t.Fatal(err)
	}
	paused := insertPullJob(t, ln.pool, pullJob{createdAt: base})
	delayed := insertPullJob(t, ln.pool, pullJob{createdAt: base})
	cappedClient := insertClient(t, ln.pool)
	setEnforcedMaxConcurrent(t, ln.pool, cappedClient, 0)
	capped := insertPullJob(t, ln.pool, pullJob{createdAt: base, clientID: &cappedClient})
	low := insertPullJob(t, ln.pool, pullJob{createdAt: base})
	normal := insertPullJob(t, ln.pool, pullJob{createdAt: base.Add(time.Second)})
	first := insertPullJob(t, ln.pool, pullJob{createdAt: base.Add(2 * time.Second)})
	next := insertPullJob(t, ln.pool, pullJob{createdAt: base.Add(3 * time.Second)})
	if _, err := ln.pool.Exec(ctx, `UPDATE jobs SET priority=CASE WHEN id=$1 THEN -1 ELSE 1 END,
      queue_paused=(id=$2), not_before=CASE WHEN id=$3 THEN now()+interval '5 minutes' END
      WHERE id=ANY($4)`, low, paused, delayed, []uuid.UUID{paused, delayed, capped, low, first, next}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		id             uuid.UUID
		pending, retry int
	}{{paused, 0, 0}, {delayed, 0, 1}, {first, 1, 0}} {
		pending, active, retry, err := imageBacklog(ctx, ln.pool, &test.id)
		if err != nil || pending != test.pending || active != 0 || retry != test.retry {
			t.Fatalf("backlog for %s = %d/%d/%d: %v", test.id, pending, active, retry, err)
		}
	}
	code, resp := pullOnce(t, live, 1)
	got, ok := pullAssignmentID(t, resp)
	if code != 200 || !ok || got != first {
		t.Fatalf("expected oldest eligible high priority job, got %v (%d)", got, code)
	}
	for _, id := range []uuid.UUID{expiring, paused, delayed, capped, normal, low, next} {
		if jobStatusOf(t, ln.pool, id) != "queued" {
			t.Fatal("unexpected job transition")
		}
	}
}
