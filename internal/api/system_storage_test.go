//go:build integration

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/db"
	"github.com/tileforge/octoconv/internal/storage"
)

type retentionBucket struct {
	live   [2]int
	writes [][2]int
	fail   bool
}

func (b *retentionBucket) CurrentRetention(context.Context) (int, int, error) {
	return b.live[0], b.live[1], nil
}

func (b *retentionBucket) SetRetention(_ context.Context, uploads, results int) error {
	if b.fail {
		return errors.New("private bucket details")
	}
	b.live = [2]int{uploads, results}
	b.writes = append(b.writes, [2]int{uploads, results})
	return nil
}

func (b *retentionBucket) Usage(context.Context) (storage.Usage, error) {
	if b.fail {
		return storage.Usage{}, errors.New("private bucket details")
	}
	return storage.Usage{Uploads: storage.Total{Objects: 2, Bytes: 42}}, nil
}

// The policy is installation-wide. Do not reuse (or reset) the caller's
// singleton, queue or event history, even under go test -count=2.
func isolatedAdminPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	parent := workerAdminPool(t)
	schema := pgx.Identifier{"operator_" + uuid.NewString()}.Sanitize()
	if _, err := parent.Exec(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := parent.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg := parent.Config()
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestOperatorStorage(t *testing.T) {
	ctx := t.Context()
	pool := isolatedAdminPool(t)
	svc := newWorkerAdminServer(pool)
	svc.SetAuditLog(audit.NewStore(pool))
	a := adminFixture{Handler: svc.Routes(), token: testClientKey}
	const path = "/v1/system/storage"
	const flag = "X-Octoconv-Storage"
	a.call(t, a.token, "GET", path, "", 404)
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "" {
		t.Fatal("feature advertised too early")
	}
	bucket := &retentionBucket{}
	admin := storage.NewAdmin(pool, bucket)
	if err := admin.Initialize(ctx, 168*time.Hour); err != nil {
		t.Fatal(err)
	}
	svc.SetStorageAdmin(admin)
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "v1" {
		t.Fatal("missing discovery")
	}
	read := func() storage.Policy {
		t.Helper()
		rec := a.call(t, a.token, "GET", path, "", 200)
		var p storage.Policy
		if json.Unmarshal(rec.Body.Bytes(), &p) != nil || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
			t.Fatal("bad policy response")
		}
		return p
	}
	initial := read()
	if initial.Custom || !initial.Applied || initial.Default != 7 || initial.Uploads != 7 || initial.Results != 7 {
		t.Fatalf("initial policy %+v", initial)
	}
	usage := a.call(t, a.token, "GET", path+"/usage", "", 200)
	if !strings.Contains(usage.Body.String(), `"bytes":"42"`) || !strings.Contains(usage.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("bad totals")
	}
	put := func(body string, status int) {
		t.Helper()
		response := a.call(t, a.token, "PUT", path+"/retention", body, status)
		if strings.Contains(response.Body.String(), "private") {
			t.Fatal("revealed storage details")
		}
	}
	body := func(p storage.Policy, u, r int, custom, confirm bool) string {
		return fmt.Sprintf(`{"revision":"%s","uploads_days":%d,"results_days":%d,"custom":%t,"confirm_shorter":%t}`, p.Revision, u, r, custom, confirm)
	}
	save := body(initial, 2, 0, true, true)
	for _, invalid := range []string{`{}`, strings.Replace(save, `:0,`, `:null,`, 1), strings.Replace(save, "{", `{"uploads_days":2,`, 1), strings.Replace(save, "{", `{"extra":2,`, 1)} {
		put(invalid, 400)
	}
	for _, invalid := range []string{body(initial, 2, 0, true, false), body(initial, 2, 0, false, true), body(initial, -1, 0, true, true), body(initial, 1, 106752, true, true)} {
		put(invalid, 422)
	}
	var job uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO jobs(operation,engine,status,created_at) VALUES('convert','image','queued',now()) RETURNING id`).Scan(&job); err != nil {
		t.Fatal(err)
	}
	// A new job can still reference older uploads or workflow outputs.
	if _, err := pool.Exec(ctx, `INSERT INTO job_inputs(job_id,ordinal,object_key) VALUES($1,0,'uploads/old')`, job); err != nil {
		t.Fatal(err)
	}
	// recordContinuation leaves the upload in job_inputs and stores the
	// accepted intermediate object separately for workflowResultInput.
	attempt := uuid.New()
	digest := strings.Repeat("b", 64)
	if _, err := pool.Exec(ctx, `INSERT INTO workflow_step_results
      (job_id, step_id, attempt_id, object_key, format, size_bytes, content_type, sha256)
      VALUES ($1,$2,$3,$4,'png',64,'image/png',$5)`, job, uuid.New(), attempt, storage.AcceptedOutputKey(job, attempt, 0, digest), digest); err != nil {
		t.Fatal(err)
	}
	put(body(initial, 7, 1, true, true), 409)
	if _, err := pool.Exec(ctx, `UPDATE jobs SET status='active' WHERE id=$1`, job); err != nil {
		t.Fatal(err)
	}
	put(body(initial, 7, 1, true, true), 409)
	put(save, 409)
	if _, err := pool.Exec(ctx, `UPDATE jobs SET status='done' WHERE id=$1`, job); err != nil {
		t.Fatal(err)
	}
	if len(bucket.writes) != 1 || read() != initial {
		t.Fatal("rejected setting changed the bucket")
	}
	put(save, 200)
	updated := read()
	if updated.Revision == initial.Revision || !updated.Custom || !updated.Applied || bucket.writes[1] != [2]int{2, 0} {
		t.Fatal("missing lifecycle write")
	}
	put(save, 409)
	put(body(updated, 2, 0, true, false), 200)
	if len(bucket.writes) != 2 {
		t.Fatal("unexpected rewrite")
	}
	// Rolling back the binary can reinstate the older default behind Core.
	bucket.live = [2]int{7, 7}
	if _, err := pool.Exec(ctx, `UPDATE jobs SET status='queued' WHERE id=$1`, job); err != nil {
		t.Fatal(err)
	}
	if err := storage.NewAdmin(pool, bucket).Initialize(ctx, 240*time.Hour); err != nil {
		t.Fatal(err)
	}
	if read().Applied || len(bucket.writes) != 2 {
		t.Fatal("reapplied after rollback with queued inputs")
	}
	if _, err := pool.Exec(ctx, `UPDATE jobs SET status='done' WHERE id=$1`, job); err != nil {
		t.Fatal(err)
	}
	if err := storage.NewAdmin(pool, bucket).Initialize(ctx, 240*time.Hour); err != nil {
		t.Fatal(err)
	}
	restarted := read()
	if restarted.Default != 10 || restarted.Uploads != 2 || restarted.Results != 0 || restarted.Revision == updated.Revision || bucket.writes[2] != [2]int{2, 0} {
		t.Fatal("override lost")
	}
	put(body(restarted, 10, 10, false, false), 422)
	bucket.fail = true
	if strings.Contains(a.call(t, a.token, "GET", path+"/usage", "", 503).Body.String(), "private") {
		t.Fatal("leaked storage error")
	}
	put(body(restarted, 1, 0, true, true), 202)
	pending := read()
	if pending.Applied || !pending.Custom {
		t.Fatal("false confirmation")
	}
	bucket.fail = false
	// A failed S3 write must not bypass the live-input guard on restart.
	if _, err := pool.Exec(ctx, `UPDATE jobs SET status='active',created_at=now()-interval '36 hours' WHERE id=$1`, job); err != nil {
		t.Fatal(err)
	}
	if err := storage.NewAdmin(pool, bucket).Initialize(ctx, 240*time.Hour); err != nil {
		t.Fatal(err)
	}
	if read().Applied || len(bucket.writes) != 3 {
		t.Fatal("restart expired active input")
	}
	put(body(pending, 1, 0, true, true), 409)
	// A lost acknowledgement after a successful write should reconcile
	// against the live rules, even if jobs have since entered the queue.
	bucket.live = [2]int{1, 0}
	if err := admin.Initialize(ctx, 240*time.Hour); err != nil {
		t.Fatal(err)
	}
	if !read().Applied || len(bucket.writes) != 3 {
		t.Fatal("live rule was not reconciled")
	}
	bucket.live = [2]int{2, 0}
	if err := admin.Initialize(ctx, 240*time.Hour); err != nil {
		t.Fatal(err)
	}
	if read().Applied {
		t.Fatal("missed drift after acknowledgement")
	}
	if _, err := pool.Exec(ctx, `UPDATE jobs SET status='done' WHERE id=$1`, job); err != nil {
		t.Fatal(err)
	}
	put(body(pending, 1, 0, true, true), 200)
	put(body(read(), 10, 10, false, true), 200)
	if !read().Applied || bucket.writes[3] != [2]int{1, 0} || bucket.writes[4] != [2]int{10, 10} {
		t.Fatal("retry failed")
	}
	events := a.events(t, "category=storage").Events
	if len(events) != 3 || events[2].Action != "storage.retention_changed" || len(events[2].Details.Changes) != 3 {
		t.Fatalf("bad audit %+v", events)
	}
	svc.operators = nil
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "" {
		t.Fatal("nonoperator discovery")
	}
	for _, request := range [][2]string{{"GET", ""}, {"GET", "/usage"}, {"PUT", "/retention"}} {
		a.call(t, a.token, request[0], path+request[1], save, 404)
		a.call(t, "", request[0], path+request[1], save, 401)
	}
}
