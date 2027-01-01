package workerproto

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
)

func TestOptimizeAVDispatchAndCompletion(t *testing.T) {
	const hostLimit = 256 << 20
	ln := startConfiguredWorkerListener(t, func(h *Handler) {
		h.SetOptimizeLimits(map[string]int64{"mp4": hostLimit})
	})
	t.Cleanup(func() { resetWorkerState(t, ln.pool) })
	live := ln.hello(t, optimizeManifest(t, "av"))
	ctx := t.Context()
	if match, ok, err := ln.repo.Lookup(ctx, "optimize", "mp4", "mp4"); err != nil || !ok || match.WorkerID != live.workerID {
		t.Fatalf("live role missing: %+v %t %v", match, ok, err)
	}
	id := uuid.New()
	const inputSize = 128 << 20
	_, err := jobs.NewRepo(ln.pool).Create(ctx, jobs.CreateParams{
		ID: id, ClientID: insertClient(t, ln.pool), Operation: OptimizeOperation, Engine: "av",
		SourceFormat: "mp4", TargetFormat: "mp4", DispatchOwner: "protocol", ProtocolAttemptBudget: time.Minute,
		CapabilityID: OptimizeAVCapability, CapabilityVersion: 1, Opts: map[string]any{"mode": "lossy", "level": "balanced"},
		Input: jobs.Input{Format: "mp4", Filename: "in.mp4", ObjectKey: storage.InputKey(id, 0, "in.mp4"), SizeBytes: inputSize},
	})
	if err != nil {
		t.Fatal(err)
	}
	update := func(sql string, args ...any) {
		t.Helper()
		if _, err := ln.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	expectQueued := func() {
		t.Helper()
		status, body := pullOnce(t, live, 1)
		if status != 200 || jobStatusOf(t, ln.pool, id) != "queued" {
			t.Fatalf("unexpected pull: %d %s", status, body)
		}
		assertEmptyPull(t, body)
	}
	update("UPDATE job_inputs SET size_bytes=$2 WHERE job_id=$1", id, hostLimit+1)
	expectQueued()
	update("UPDATE job_inputs SET size_bytes=$2 WHERE job_id=$1", id, inputSize)
	update("INSERT INTO job_inputs(job_id,ordinal,object_key,format,size_bytes) VALUES ($1,1,'extra','mp4',10)", id)
	expectQueued()
	update("DELETE FROM job_inputs WHERE job_id=$1 AND ordinal=1", id)
	update("UPDATE worker_sessions SET pull_window_started=NULL WHERE id=$1", live.sessionID)
	defer update("UPDATE server_settings SET upload_mib=NULL WHERE singleton")
	update("UPDATE server_settings SET upload_mib=64 WHERE singleton")
	expectQueued()
	update("UPDATE server_settings SET upload_mib=192 WHERE singleton")
	status, body := pullOnce(t, live, 1)
	var pull pullWire
	if status != 200 || json.Unmarshal(body, &pull) != nil || len(pull.Assignments) != 1 {
		t.Fatalf("missing assignment: %d %s", status, body)
	}
	a := pull.Assignments[0]
	if a.JobID != id.String() || a.CapabilityID != OptimizeAVCapability || a.CapabilityVersion != 1 || a.Limits.MaxOutputBytes != 192<<20 ||
		len(a.Inputs) != 1 || a.Inputs[0].Role != "source" || a.Inputs[0].Format != "mp4" ||
		len(a.Outputs) != 1 || a.Outputs[0].Role != "primary" || a.Outputs[0].Format != "mp4" {
		t.Fatal("unexpected media assignment")
	}
	attemptID := uuid.MustParse(a.AttemptID)
	path := attemptPaths(live.addr, attemptID)[3]
	complete := func(data []byte, size, want int) {
		t.Helper()
		live.store.put(storage.AttemptOutputKey(attemptID, 0), data)
		art := primaryArtifact("mp4", "video/mp4", fmt.Sprintf("%x", sha256.Sum256(data)), 0, size)
		status, _, response := postAttempt(t, live, path, a.AttemptToken, completeArtifacts(t, art))
		if status != want || (want != 200 && outputCount(t, ln.pool, id) != 0) {
			t.Fatalf("complete %d, want %d: %s", status, want, response)
		}
	}
	data := []byte("\x00\x00\x00\x18ftypisom")
	complete(data, inputSize+1, http.StatusConflict)
	update("UPDATE server_settings SET upload_mib=64 WHERE singleton")
	complete(data, len(data), http.StatusConflict)
	update("UPDATE server_settings SET upload_mib=192 WHERE singleton")
	complete([]byte("foreign"), 7, http.StatusConflict)
	complete(data, len(data), http.StatusOK)
	if outputCount(t, ln.pool, id) != 1 || jobStatusOf(t, ln.pool, id) != "done" {
		t.Fatal("expected one published result")
	}
	update("UPDATE worker_sessions SET manifest_sha256=NULL WHERE id=$1", live.sessionID)
	if _, ok, err := ln.repo.Lookup(ctx, "optimize", "mp4", "mp4"); err != nil || ok {
		t.Fatalf("stale role advertised: %t %v", ok, err)
	}
}
