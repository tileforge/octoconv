package workerproto

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func queuedPreview(t *testing.T, ln workerListener) uuid.UUID {
	t.Helper()
	id := insertPullJob(t, ln.pool, pullJob{capability: "octoconv.render.image"})
	if _, err := ln.pool.Exec(t.Context(), `UPDATE jobs SET operation='render', target_format='png', options='{}' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPreviewClaimRechecksApproval(t *testing.T) {
	ln := startWorkerListener(t)
	t.Cleanup(func() { resetWorkerState(t, ln.pool) })
	wide := []byte(strings.Replace(imagePreview, `"from":"jpg"`, `"from":"png","to":"png"},{"from":"jpg"`, 1))
	old := ln.hello(t, wide)
	id := queuedPreview(t, ln)
	replace := func(raw []byte) liveSession {
		if err := ln.repo.Approve(t.Context(), old.workerID, raw); err != nil {
			t.Fatal(err)
		}
		current := old
		current.manifest = raw
		return helloAgain(t, current)
	}
	narrower := replace([]byte(imagePreview))
	status, body := pullOnce(t, narrower, 1)
	if status != 200 {
		t.Fatal(status)
	}
	assertEmptyPull(t, body)
	if jobStatusOf(t, ln.pool, id) != "queued" {
		t.Fatal("removed pair claimed")
	}
	// The replacement supports the format again but the previous session
	// did not authenticate against this manifest.
	fresh := replace(append(wide, '\n'))
	status, body = pullOnce(t, old, 1)
	var reply pullWire
	if status != 200 || json.Unmarshal(body, &reply) != nil || !reply.Control.Drain || len(reply.Assignments) != 0 {
		t.Fatalf("expected drain with no assignment: %d %s", status, body)
	}
	var holds int
	if err := ln.pool.QueryRow(t.Context(), "SELECT count(*) FROM worker_slot_holds WHERE job_id=$1", id).Scan(&holds); err != nil || holds != 0 {
		t.Fatalf("blocked preview took %d holds: %v", holds, err)
	}
	status, body = pullOnce(t, fresh, 1)
	if status != 200 || json.Unmarshal(body, &reply) != nil || len(reply.Assignments) != 1 || reply.Assignments[0].JobID != id.String() {
		t.Fatalf("newly authorized preview not assigned: %d %s", status, body)
	}
}
