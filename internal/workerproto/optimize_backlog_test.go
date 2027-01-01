package workerproto

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
)

func TestOptimizePullSkipsOverLimitBacklog(t *testing.T) {
	ln := startConfiguredWorkerListener(t, func(h *Handler) {
		h.SetOptimizeLimits(map[string]int64{"mp4": 96 << 20})
	})
	t.Cleanup(func() { resetWorkerState(t, ln.pool) })
	live := ln.hello(t, optimizeManifest(t, "av"))
	ctx := t.Context()
	if _, err := ln.pool.Exec(ctx, "UPDATE worker_identities SET max_slots=2 WHERE worker_id=$1", live.workerID); err != nil {
		t.Fatal(err)
	}
	client := insertClient(t, ln.pool)
	repo := jobs.NewRepo(ln.pool)
	enqueue := func(size int64) uuid.UUID {
		t.Helper()
		id := uuid.New()
		_, err := repo.Create(ctx, jobs.CreateParams{
			ID: id, ClientID: client, Operation: OptimizeOperation, Engine: "av",
			SourceFormat: "mp4", TargetFormat: "mp4", DispatchOwner: "protocol", ProtocolAttemptBudget: time.Minute,
			CapabilityID: OptimizeAVCapability, CapabilityVersion: 1, Opts: map[string]any{"mode": "lossless"},
			Input: jobs.Input{Format: "mp4", Filename: "in.mp4", ObjectKey: storage.InputKey(id, 0, "in.mp4"), SizeBytes: size},
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	// More than a pull's 32 skips. Half exceed a new operator cap, the
	// rest exceed the host ceiling even when the operator raises the cap.
	var first uuid.UUID
	for i := range 64 {
		size := int64(128 << 20)
		if i >= 32 {
			size = 80 << 20
		}
		id := enqueue(size)
		if i == 32 {
			first = id
		}
	}
	setLimit := func(value any) {
		t.Helper()
		if _, err := ln.pool.Exec(ctx, "UPDATE server_settings SET upload_mib=$1 WHERE singleton", value); err != nil {
			t.Fatal(err)
		}
	}
	defer setLimit(nil)
	setLimit(64)
	small := enqueue(1 << 20)
	expect := func(id uuid.UUID) {
		t.Helper()
		status, body := pullOnce(t, live, 1)
		var pull pullWire
		if status != 200 || json.Unmarshal(body, &pull) != nil || len(pull.Assignments) != 1 || pull.Assignments[0].JobID != id.String() {
			t.Fatalf("eligible job %s hidden by older oversized jobs (HTTP %d, %d assignments)", id, status, len(pull.Assignments))
		}
	}
	expect(small)
	setLimit(192)
	expect(first)
}
