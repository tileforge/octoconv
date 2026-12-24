//go:build integration

package api

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/jobs"
)

const queuePath = "/v1/system/queue"

func TestOperatorQueue(t *testing.T) {
	ctx := t.Context()
	pool := isolatedAdminPool(t)
	s := newWorkerAdminServer(pool)
	s.repo = jobs.NewRepo(pool)
	s.SetAuditLog(audit.NewStore(pool))
	a := adminFixture{Handler: s.Routes(), token: testClientKey}
	const flag = "X-Octoconv-Queue"
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "v1" {
		t.Fatal("missing capability")
	}
	page := func(query string) jobs.QueuePage {
		t.Helper()
		rec := a.call(t, a.token, "GET", queuePath+query, "", 200)
		var p jobs.QueuePage
		if json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Jobs == nil || p.SnapshotAt.IsZero() || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
			t.Fatal("invalid queue response")
		}
		if strings.Contains(rec.Body.String(), "private") {
			t.Fatal("exposed job data")
		}
		return p
	}
	if len(page("").Jobs) != 0 {
		t.Fatal("expected empty queue")
	}
	client := uuid.New()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO clients(id,name) VALUES($1,'Factory')`, client)
	add := func(priority int) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO jobs(id,client_id,operation,engine,status,priority,dispatch_owner,capability_id,
          capability_version,protocol_deadline,callback_url,options,created_at)
          VALUES($1,$2,'convert','image','queued',$3,'protocol','octoconv.convert.image',
          1,now()+interval '1 hour','https://private.invalid','{"private":true}','2026-01-01Z')`, id, client, priority)
		return id
	}
	low := add(-1)
	normal := add(0)
	high := add(1)
	delayed := add(0)
	expired := add(1)
	exec(`UPDATE jobs SET not_before=now()+interval '5 minutes' WHERE id=$1`, delayed)
	exec(`UPDATE jobs SET protocol_deadline=now()-interval '1 minute' WHERE id=$1`, expired)
	exec(`INSERT INTO jobs(client_id,operation,engine,status) VALUES($1,'convert','image','queued')`, client)
	first := page("?limit=2")
	if first.Waiting != 3 || first.Delayed != 1 || first.Paused != 0 || len(first.Jobs) != 2 || first.Jobs[0].ID != high || first.Next == nil {
		t.Fatalf("wrong first page %+v", first)
	}
	cursor := url.QueryEscape(*first.Next)
	tail := page("?limit=2&cursor=" + cursor)
	if len(tail.Jobs) != 2 || tail.Next != nil || tail.Jobs[1].ID != low || tail.Jobs[0].ID == first.Jobs[1].ID {
		t.Fatal("priority cursor lost a job")
	}
	for _, q := range []string{"priority=0", "engine=image", "q=factory", "state=paused"} {
		a.call(t, a.token, "GET", queuePath+"?cursor="+cursor+"&"+q, "", 400)
	}
	for _, q := range []string{"priority=2", "state=done", "engine=other", "limit=101", "limit=0", "q=%00", "state=waiting&state=paused", "extra=1"} {
		a.call(t, a.token, "GET", queuePath+"?"+q, "", 422)
	}
	if len(page("?q=fACTory&priority=0&engine=image").Jobs) != 2 || len(page("?q="+client.String()).Jobs) != 4 || len(page("?engine=cad").Jobs) != 0 {
		t.Fatal("incorrect filters")
	}
	get := func(id uuid.UUID) jobs.QueueJob { return page("?q=" + id.String()).Jobs[0] }
	change := func(row jobs.QueueJob, action, extra string, want int) {
		t.Helper()
		method := "POST"
		if action == "priority" {
			method = "PUT"
		}
		a.call(t, a.token, method, queuePath+"/"+row.ID.String()+"/"+action, fmt.Sprintf(`{"revision":%q%s}`, row.Revision, extra), want)
	}
	change(get(normal), "priority", `,"priority":0`, 204)
	row := get(low)
	change(row, "priority", `,"priority":2`, 422)
	change(row, "priority", `,"priority":null`, 422)
	change(row, "priority", `,"priority":1,"priority":0`, 400)
	change(row, "priority", `,"priority":1`, 204)
	change(row, "cancel", "", 409)
	if get(low).Priority != 1 {
		t.Fatal("priority lost")
	}
	held := get(delayed)
	change(held, "pause", "", 204)
	if p := page("?state=paused"); len(p.Jobs) != 1 || p.Jobs[0].ID != delayed || p.Delayed != 0 || p.Waiting != 3 || p.Paused != 1 {
		t.Fatal("paused retry counted twice")
	}
	change(get(delayed), "resume", "", 204)
	resumed := get(delayed)
	if resumed.State != "delayed" || !resumed.NotBefore.Equal(*held.NotBefore) || !resumed.Deadline.Equal(held.Deadline) {
		t.Fatal("pause changed retry or deadline")
	}
	change(resumed, "cancel", "", 204)
	change(resumed, "cancel", "", 409)
	var charged int
	if err := pool.QueryRow(ctx, `SELECT sum(job_count) FROM client_usage_daily WHERE client_id=$1 AND status='canceled'`, client).Scan(&charged); err != nil || charged != 1 {
		t.Fatalf("usage %d %v", charged, err)
	}
	old := get(high)
	exec(`UPDATE jobs SET status='active' WHERE id=$1`, high)
	change(old, "cancel", "", 409)
	change(old, "priority", `,"priority":-1`, 409)
	if p := page(""); len(p.Jobs) != 2 {
		t.Fatal("nonqueued jobs visible")
	}
	events := a.events(t, "category=job").Events
	if len(events) != 4 || events[0].Action != "job.canceled" || events[1].Action != "job.resumed" || events[2].Action != "job.paused" || events[3].Action != "job.priority_changed" || len(events[3].Details.Changes) != 1 {
		t.Fatalf("unexpected audit %+v", events)
	}
	s.operators = nil
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "" {
		t.Fatal("operator discovery exposed")
	}
	for _, x := range []struct{ method, path string }{{"GET", ""}, {"PUT", "/" + normal.String() + "/priority"}, {"POST", "/" + normal.String() + "/pause"}, {"POST", "/" + normal.String() + "/resume"}, {"POST", "/" + normal.String() + "/cancel"}} {
		a.call(t, a.token, x.method, queuePath+x.path, "{}", 404)
		a.call(t, "", x.method, queuePath+x.path, "{}", 401)
	}
}
