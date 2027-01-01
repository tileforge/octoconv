//go:build integration

package workerproto

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/jobs"
)

type recordedOutcome struct {
	id             *uuid.UUID
	engine, status string
	elapsed        time.Duration
}

type recordedOutcomes chan recordedOutcome

func (events recordedOutcomes) observe(id *uuid.UUID, engine, status string, elapsed time.Duration) {
	events <- recordedOutcome{id, engine, status, elapsed}
}

func TestProtocolWorkflowReportsFinalCommitOnce(t *testing.T) {
	restoreJitter(t)
	events := make(recordedOutcomes, 8)
	env := observedChain(t, 4, events.observe)
	first := oneAssignment(t, env.sessions[0])
	acceptArtifact(t, env.sessions[0], first, "png", "image/png", []byte("png!"))
	failTimeout(t, env.sessions[1], oneAssignment(t, env.sessions[1]), "retry step")
	if len(events) != 0 {
		t.Fatal("continuation or transient failure counted as a terminal job")
	}
	second := oneAssignment(t, env.sessions[1])
	if _, err := env.pool.Exec(t.Context(), `UPDATE jobs SET started_at=now()-interval '2 seconds' WHERE id=$1`, env.jobID); err != nil {
		t.Fatal(err)
	}
	payload := []byte("jpg!")
	reply := acceptArtifact(t, env.sessions[1], second, "jpg", "image/jpeg", payload)
	replayArtifact(t, env.sessions[1], second, "jpg", "image/jpeg", payload, reply)
	if len(events) != 1 {
		t.Fatalf("terminal observations after replay: %d", len(events))
	}
	got := <-events
	if got.id == nil || *got.id != env.clientID || got.engine != "image" || got.status != jobs.StatusDone || got.elapsed < 2*time.Second {
		t.Fatalf("unexpected committed outcome %+v", got)
	}
}

func TestProtocolFailureObservesOnlyCommittedJobs(t *testing.T) {
	pool := testPool(t)
	repo := jobs.NewRepo(pool)
	events := make(recordedOutcomes, 8)
	repo.SetProtocolObserver(events.observe)
	id := insertPullJob(t, pool, pullJob{})
	reject := errors.New("abort after transition")
	err := repo.WithProtocolTx(t.Context(), func(tx *jobs.ProtocolTx) error {
		if err := repo.FailProtocolIn(t.Context(), tx, id, "engine_error", "rollback"); err != nil {
			return err
		}
		return reject
	})
	if !errors.Is(err, reject) || len(events) != 0 || jobStatusOf(t, pool, id) != jobs.StatusQueued {
		t.Fatalf("rollback emitted outcome or changed job: %v", err)
	}
	if err := repo.FailProtocol(t.Context(), id, "engine_error", "committed"); err != nil {
		t.Fatal(err)
	}
	if err := repo.FailProtocol(t.Context(), id, "engine_error", "duplicate"); err == nil || len(events) != 1 {
		t.Fatalf("expected one failure, got %d", len(events))
	}
	if got := <-events; got.id != nil || got.status != jobs.StatusFailed || got.elapsed != 0 {
		t.Fatalf("queued failure %+v", got)
	}
}

func TestProtocolCancellationSkipsLegacy(t *testing.T) {
	pool := testPool(t)
	repo := jobs.NewRepo(pool)
	events := make(recordedOutcomes, 8)
	repo.SetProtocolObserver(events.observe)
	for _, owner := range []string{"legacy", "protocol"} {
		id := insertPullJob(t, pool, pullJob{owner: owner})
		if err := repo.Cancel(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	if len(events) != 1 || (<-events).status != jobs.StatusCanceled {
		t.Fatal("expected only the canceled protocol job")
	}
}
