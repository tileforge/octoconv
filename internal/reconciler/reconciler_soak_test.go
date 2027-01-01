package reconciler

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tileforge/octoconv/internal/db"
	"github.com/tileforge/octoconv/internal/jobs"
)

// newSoakTestPool mirrors internal/jobs/repo_test.go's newTestRepo helper
// (same DATABASE_URL skip guard, same db.Connect/db.Migrate/t.Cleanup
// sequence). It lives here, duplicated rather than imported, because this
// file is in package reconciler and cannot reach jobs' unexported test
// helpers across package boundaries.
func newSoakTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL not set; skipping soak test")
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx)
	if err != nil {
		t.Fatalf("db.Connect: %v", err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// createSoakTestClient mirrors internal/jobs/repo_test.go's createTestClient
// helper: inserts a minimal clients row (name only) so a soak-test job can
// satisfy the jobs.client_id foreign key.
func createSoakTestClient(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := pool.QueryRow(context.Background(),
		"INSERT INTO clients (name) VALUES ($1) RETURNING id", "reconciler-soak-test-client",
	).Scan(&id)
	if err != nil {
		t.Fatalf("create soak test client: %v", err)
	}
	return id
}

// Exercise a real stale row so a missing fixture cannot look like a safe skip.
// Legacy jobs below the cap must keep their status and recovery history.
func checkLegacySweep(t *testing.T, repo *jobs.Repo, jobID uuid.UUID, status string, recoveries int) {
	t.Helper()
	ctx := t.Context()
	cfg := Config{QueuedStaleAfter: time.Second, ActiveStaleAfter: time.Second, MaxRecoveries: 2}
	time.Sleep(time.Second + 300*time.Millisecond)
	stale, err := repo.FindStale(ctx, cfg.QueuedStaleAfter, cfg.ActiveStaleAfter)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, j := range stale {
		if j.ID == jobID && j.Status == status {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected stale %s job %s", status, jobID)
	}
	enq := &fakeEnqueuer{}
	s := NewSweeper(repo, enq, cfg)
	for range 2 {
		s.sweep(ctx)
	}
	for _, id := range enq.imageCallIDs() {
		if id == jobID {
			t.Fatal("sent a legacy job to a retired image queue")
		}
	}
	j, err := repo.Get(ctx, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if j.Status != status {
		t.Fatalf("status = %s, want %s", j.Status, status)
	}
	if got, err := repo.RecoveryCount(ctx, jobID); err != nil || got != recoveries {
		t.Fatalf("recoveries = %d, want %d, err = %v", got, recoveries, err)
	}
}

func TestSoakPreservesLegacyQueueBelowCap(t *testing.T) {
	pool := newSoakTestPool(t)
	repo := jobs.NewRepo(pool)
	clientID := createSoakTestClient(t, pool)

	jobID, err := repo.Create(context.Background(), jobs.CreateParams{
		ClientID:     clientID,
		Operation:    "convert",
		Engine:       "image",
		SourceFormat: "png",
		TargetFormat: "webp",
		Input:        jobs.Input{ObjectKey: "uploads/soak/0-in.png", Filename: "in.png", Format: "png"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := repo.RequeueStale(t.Context(), jobID, "stale_queued"); err != nil {
		t.Fatal(err)
	}
	checkLegacySweep(t, repo, jobID, jobs.StatusQueued, 1)
}

// Jobs that reached the recovery cap before the upgrade must still fail
// on a real sweeper tick once they cross the staleness threshold.
func TestSoakExhaustsAtCap(t *testing.T) {
	pool := newSoakTestPool(t)
	repo := jobs.NewRepo(pool)
	clientID := createSoakTestClient(t, pool)

	jobID, err := repo.Create(context.Background(), jobs.CreateParams{
		ClientID:     clientID,
		Operation:    "convert",
		Engine:       "image",
		SourceFormat: "png",
		TargetFormat: "webp",
		Input:        jobs.Input{ObjectKey: "uploads/soak/0-exhaust.png", Filename: "in.png", Format: "png"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	enq := &fakeEnqueuer{}
	cfg := Config{
		QueuedStaleAfter: 1 * time.Second,
		ActiveStaleAfter: 1 * time.Second,
		SweepInterval:    300 * time.Millisecond,
		MaxRecoveries:    2,
	}
	for range cfg.MaxRecoveries {
		if err := repo.RequeueStale(t.Context(), jobID, "stale_queued"); err != nil {
			t.Fatal(err)
		}
	}
	s := NewSweeper(repo, enq, cfg)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		s.Run(ctx)
	}()
	defer func() {
		cancel()
		<-stopped
	}()

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		j, err := repo.Get(context.Background(), jobID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if j.Status == jobs.StatusFailed {
			// Terminal state reached under real elapsed time. Now confirm the
			// exhaustion was recorded in job_events (mirrors TestMarkFailed's
			// detail-round-trip query style, internal/jobs/repo_test.go).
			var count int
			if err := pool.QueryRow(context.Background(),
				`SELECT count(*) FROM job_events WHERE job_id = $1 AND to_status = 'failed' AND detail->>'action' = 'reconciler_exhausted'`,
				jobID,
			).Scan(&count); err != nil {
				t.Fatalf("query job_events: %v", err)
			}
			if count != 1 {
				t.Fatalf("expected one reconciler_exhausted job_events row, got %d", count)
			}
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatal("job did not reach terminal failed state within 15s of real elapsed time")
}

// A stale legacy attempt stays active until an explicit transition. Recreate
// a historical requeue, then verify only the successful replacement attempt
// contributes to the client usage rollup.
func TestSoakStaleRecoveryCountsUsageExactlyOnce(t *testing.T) {
	pool := newSoakTestPool(t)
	repo := jobs.NewRepo(pool)
	clientID := createSoakTestClient(t, pool)

	const inputBytes = 500
	const outputBytes = 50

	jobID, err := repo.Create(context.Background(), jobs.CreateParams{
		ClientID:     clientID,
		Operation:    "convert",
		Engine:       "image",
		SourceFormat: "png",
		TargetFormat: "webp",
		Input:        jobs.Input{ObjectKey: "uploads/soak/0-race-in.png", Filename: "in.png", Format: "png", SizeBytes: inputBytes},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := repo.MarkActive(context.Background(), jobID); err != nil {
		t.Fatalf("MarkActive (original attempt): %v", err)
	}

	checkLegacySweep(t, repo, jobID, jobs.StatusActive, 0)
	if err := repo.RequeueStale(t.Context(), jobID, "stale_active"); err != nil {
		t.Fatal(err)
	}

	// The original worker cannot complete a requeued job.
	zombieErr := repo.MarkDone(context.Background(), jobID, 250*time.Millisecond)
	if zombieErr == nil {
		t.Fatal("zombie MarkDone succeeded, want an illegal-transition error (queued -> done)")
	}
	if !strings.Contains(zombieErr.Error(), "illegal transition") {
		t.Fatalf("zombie MarkDone error = %v, want it to contain %q", zombieErr, "illegal transition")
	}

	// The replacement attempt completes normally.
	if err := repo.MarkActive(context.Background(), jobID); err != nil {
		t.Fatalf("MarkActive (recovered attempt): %v", err)
	}
	if err := repo.AddOutput(context.Background(), jobID, jobs.Output{
		Ordinal: 0, ObjectKey: "results/soak/0-race-out.webp", Filename: "out.webp",
		Format: "webp", SizeBytes: outputBytes, ContentType: "image/webp",
	}); err != nil {
		t.Fatalf("AddOutput (recovered attempt): %v", err)
	}
	if err := repo.MarkDone(context.Background(), jobID, 400*time.Millisecond); err != nil {
		t.Fatalf("MarkDone (recovered attempt) = %v, want nil", err)
	}

	// Only the successful attempt contributes to usage.
	rows, err := pool.Query(context.Background(),
		`SELECT job_count, bytes_in, bytes_out, wall_seconds, status FROM client_usage_daily WHERE client_id = $1`,
		clientID,
	)
	if err != nil {
		t.Fatalf("query client_usage_daily: %v", err)
	}
	defer rows.Close()

	var rowCount int
	var jobCount, bytesIn, bytesOut int64
	var wallSeconds float64
	var status string
	for rows.Next() {
		rowCount++
		if err := rows.Scan(&jobCount, &bytesIn, &bytesOut, &wallSeconds, &status); err != nil {
			t.Fatalf("scan client_usage_daily row: %v", err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate client_usage_daily rows: %v", err)
	}

	if rowCount != 1 {
		t.Fatalf("client_usage_daily row count = %d, want exactly 1", rowCount)
	}
	if jobCount != 1 {
		t.Fatalf("job_count = %d, want exactly 1 (the zombie's rejected MarkDone must not double-count)", jobCount)
	}
	if status != jobs.StatusDone {
		t.Fatalf("status = %q, want %q", status, jobs.StatusDone)
	}
	if bytesIn != inputBytes {
		t.Fatalf("bytes_in = %d, want %d", bytesIn, inputBytes)
	}
	if bytesOut != outputBytes {
		t.Fatalf("bytes_out = %d, want %d", bytesOut, outputBytes)
	}
	if wallSeconds <= 0 {
		t.Fatalf("wall_seconds = %v, want > 0", wallSeconds)
	}
}

// TestSoakExhaustedJobIsAccounted proves the path Task 2 wired (reconciler
// exhaustion -> MarkFailed -> client_usage_daily) against live Postgres --
// it has no other coverage (reconciler_test.go's fakeStore never touches
// real Postgres). MaxRecoveries is deliberately 0 so the very first sweep
// after QueuedStaleAfter is crossed drives the job straight to
// reconciler_exhausted, keeping the test fast without needing multiple
// recovery round-trips.
func TestSoakExhaustedJobIsAccounted(t *testing.T) {
	pool := newSoakTestPool(t)
	repo := jobs.NewRepo(pool)
	clientID := createSoakTestClient(t, pool)

	jobID, err := repo.Create(context.Background(), jobs.CreateParams{
		ClientID:     clientID,
		Operation:    "convert",
		Engine:       "image",
		SourceFormat: "png",
		TargetFormat: "webp",
		Input:        jobs.Input{ObjectKey: "uploads/soak/0-exhaust-acct.png", Filename: "in.png", Format: "png", SizeBytes: 10},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	enq := &fakeEnqueuer{}
	cfg := Config{
		QueuedStaleAfter: 1 * time.Second,
		ActiveStaleAfter: 1 * time.Hour, // irrelevant: this job never goes active
		SweepInterval:    1 * time.Hour, // irrelevant: sweep() is called directly
		MaxRecoveries:    0,             // exhausts on the very first sweep past staleness
	}
	s := NewSweeper(repo, enq, cfg)

	// Cross QueuedStaleAfter by genuinely waiting (same discipline as every
	// other soak test in this file).
	time.Sleep(cfg.QueuedStaleAfter + 300*time.Millisecond)
	s.sweep(context.Background())

	j, err := repo.Get(context.Background(), jobID)
	if err != nil {
		t.Fatalf("Get after sweep: %v", err)
	}
	if j.Status != jobs.StatusFailed {
		t.Fatalf("status after sweep = %q, want %q (reconciler_exhausted)", j.Status, jobs.StatusFailed)
	}

	var jobCount int64
	var status string
	if err := pool.QueryRow(context.Background(),
		`SELECT job_count, status FROM client_usage_daily WHERE client_id = $1 AND status = 'failed'`,
		clientID,
	).Scan(&jobCount, &status); err != nil {
		t.Fatalf("query client_usage_daily: %v", err)
	}
	if jobCount != 1 {
		t.Fatalf("job_count = %d, want exactly 1", jobCount)
	}
	if status != jobs.StatusFailed {
		t.Fatalf("status = %q, want %q", status, jobs.StatusFailed)
	}
}
