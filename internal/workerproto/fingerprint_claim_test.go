package workerproto

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
)

func TestFingerprintClaim(t *testing.T) {
	ln := startWorkerListener(t)
	t.Cleanup(func() { resetWorkerState(t, ln.pool) })
	ctx := t.Context()
	check := func(ready bool) {
		t.Helper()
		m, ok, err := ln.repo.Lookup(ctx, "fingerprint", "STP", "json")
		if err != nil || ok != ready || ok && !m.MatchesDataPair("fingerprint", "step", "json") {
			t.Fatalf("lookup: %+v %t %v", m, ok, err)
		}
		owners, err := ln.repo.FormatOwners(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range owners {
			if o.CapabilityID == FingerprintCapability && (o.State == "ready") != ready {
				t.Fatalf("wrong status %+v", o)
			}
		}
	}
	check(false)
	live := ln.hello(t, readPositiveFixture(t, "manifest-cad-fingerprint.json"))
	check(true)
	id := uuid.New()
	_, err := jobs.NewRepo(ln.pool).Create(ctx, jobs.CreateParams{
		ID: id, ClientID: insertClient(t, ln.pool), Operation: FingerprintOperation, Engine: "cad",
		SourceFormat: "step", TargetFormat: "json", DispatchOwner: "protocol", ProtocolAttemptBudget: time.Minute,
		CapabilityID: FingerprintCapability, CapabilityVersion: 1, Opts: map[string]any{},
		Input: jobs.Input{Format: "step", Filename: "in.stp", ObjectKey: storage.InputKey(id, 0, "in.stp"), SizeBytes: 1024},
	})
	if err != nil {
		t.Fatal(err)
	}
	update := func(q string, v uuid.UUID) {
		t.Helper()
		if _, err := ln.pool.Exec(ctx, q, v); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		"UPDATE jobs SET target_format='png' WHERE id=$1",
		`UPDATE jobs SET target_format='json', options='{"flag":true}' WHERE id=$1`,
		`WITH reset AS (UPDATE jobs SET options='{}' WHERE id=$1) INSERT INTO job_inputs(job_id,ordinal,object_key,format,size_bytes) VALUES ($1,1,'extra','step',10)`,
	} {
		update(q, id)
		update("UPDATE worker_sessions SET pull_window_started=NULL WHERE id=$1", live.sessionID)
		status, body := pullOnce(t, live, 1)
		if status != 200 || jobStatusOf(t, ln.pool, id) != "queued" {
			t.Fatalf("invalid assignment: %d %s", status, body)
		}
		assertEmptyPull(t, body)
	}
	update("DELETE FROM job_inputs WHERE job_id=$1 AND ordinal=1", id)
	status, body := pullOnce(t, live, 1)
	var pull pullWire
	if status != 200 || json.Unmarshal(body, &pull) != nil || len(pull.Assignments) != 1 {
		t.Fatalf("missing assignment: %d %s", status, body)
	}
	a := pull.Assignments[0]
	if a.JobID != id.String() || a.CapabilityID != FingerprintCapability || a.CapabilityVersion != 1 || a.Limits.MaxOutputBytes != MaxFingerprintOutput ||
		len(a.Inputs) != 1 || a.Inputs[0].Role != "source" || a.Inputs[0].Format != "step" ||
		len(a.Outputs) != 1 || a.Outputs[0].Role != "primary" || a.Outputs[0].Format != "json" {
		t.Fatalf("unexpected fingerprint assignment: %+v", a)
	}
	attempt := uuid.MustParse(a.AttemptID)
	for _, raw := range []string{"{}", testFingerprint + strings.Repeat(" ", MaxFingerprintOutput), testFingerprint} {
		live.store.put(storage.AttemptOutputKey(attempt, 0), []byte(raw))
		art := primaryArtifact("json", "application/json", fmt.Sprintf("%x", sha256.Sum256([]byte(raw))), 0, len(raw))
		status, _, response := postAttempt(t, live, attemptPaths(live.addr, attempt)[3], a.AttemptToken, completeArtifacts(t, art))
		if raw == testFingerprint {
			if status != 200 || outputCount(t, ln.pool, id) != 1 || jobStatusOf(t, ln.pool, id) != "done" {
				t.Fatalf("expected one published result: %d %s", status, response)
			}
		} else if status != 409 || outputCount(t, ln.pool, id) != 0 {
			t.Fatalf("invalid output: %d %s", status, response)
		}
	}
	update("UPDATE worker_sessions SET manifest_sha256=NULL WHERE id=$1", live.sessionID)
	check(false)
}
