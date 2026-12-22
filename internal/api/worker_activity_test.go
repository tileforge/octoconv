package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestSystemWorkersActivity(t *testing.T) {
	pool := workerAdminPool(t)
	id, capID := insertListedWorker(t, pool)
	other, _ := insertListedWorker(t, pool)
	live := insertListedSession(t, pool, id, "2 minutes", "3 seconds")
	offline := insertListedSession(t, pool, id, "2 minutes", "35 seconds")
	draining := insertListedSession(t, pool, id, "2 minutes", "2 seconds")
	closed := insertListedSession(t, pool, id, "2 minutes", "2 seconds")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE worker_identities SET max_slots=3 WHERE worker_id=$1`, id)
	exec(`UPDATE worker_sessions SET free_slots=5,worker_version='build-1',cpu_percent=123.5,memory_bytes=1048576,process_uptime_seconds=62 WHERE worker_id=$1`, id)
	exec(`UPDATE worker_sessions SET drain_at=now() WHERE id=$1`, draining.sessionID)
	exec(`UPDATE worker_sessions SET closed_at=now() WHERE id=$1`, closed.sessionID)
	for _, session := range []uuid.UUID{live.sessionID, closed.sessionID} {
		exec(`INSERT INTO worker_slot_holds(id,owner_key,session_id,state) VALUES($1,$2,$3,'active')`, uuid.New(), id.String(), session)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM jobs WHERE capability_id=$1", capID) })
	exec(`INSERT INTO jobs(operation, engine, status, dispatch_owner,capability_id,capability_version,not_before,protocol_deadline)
		SELECT 'convert','image','queued','protocol',$1,version,now()+backoff,now()+ttl
		FROM (VALUES(1,interval '-1 minute',interval '5 minutes'),
		(1,interval '1 minute',interval '2 minutes'), (1,interval '1 minute',interval '-1 minute'),
		(2,interval '-1 minute',interval '5 minutes')) t(version,backoff,ttl)`, capID)
	exec(`INSERT INTO jobs(operation,engine,status,dispatch_owner,capability_id,capability_version,attempts,started_at,finished_at)
		SELECT 'convert','image',state,owner,$1,version,3,now()-age-runtime,now()-age
		FROM (VALUES
			('done','protocol',1,interval '1 minute',interval '1 second'),
			('done','protocol',1,interval '1 minute',interval '2 seconds'),
			('done','protocol',1,interval '11 minutes',interval '9 seconds'),
			('failed','protocol',1,interval '4 minutes',NULL),
			('canceled','protocol',1,interval '10 minutes',interval '5 minutes'),
			('done','legacy',1,interval '10 minutes',interval '7 minutes'),
			('done','protocol',2,interval '5 minutes',interval '5 minutes'),
			('done','protocol',1,interval '2 hours',interval '4 seconds'),
			('failed','protocol',1,interval '3 days',NULL),
			('failed','protocol',1,interval '10 days',NULL)
		) t(state,owner,version,age,runtime)`, capID)

	router := newWorkerAdminServer(pool).Routes()
	get := func(query string, code int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authed(httptest.NewRequest(http.MethodGet, "/v1/system/workers"+query, nil)))
		if rec.Code != code {
			t.Fatalf("%s status %d: %s", query, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	for _, suffix := range []string{"", "?include=dispatch"} {
		raw := get(suffix, 200)
		if strings.Contains(raw, `"activity"`) || strings.Contains(raw, `"runtime"`) {
			t.Fatal("legacy response changed")
		}
	}
	for _, suffix := range []string{"?window=1h", "?include=dispatch&window=8d", "?include=dispatch&window=1h&window=24h"} {
		get(suffix, 400)
	}
	load := func(window string) workerproto.WorkerView {
		t.Helper()
		var result struct {
			Workers []workerproto.WorkerView `json:"workers"`
		}
		if err := json.Unmarshal([]byte(get("?include=dispatch&window="+window, 200)), &result); err != nil {
			t.Fatal(err)
		}
		empty, ok := listedWorker(result.Workers, other)
		if !ok || empty.Activity == nil || empty.Activity.AverageMS != nil || empty.Activity.Succeeded != 0 || empty.Activity.FreeSlots != 0 {
			t.Fatal("unexpected empty worker")
		}
		view, ok := listedWorker(result.Workers, id)
		if !ok || view.Activity == nil {
			t.Fatal("missing activity")
		}
		return view
	}
	view := load("1h")
	a := view.Activity
	if a.SlotLimit != 3 || a.BusySlots != 2 || a.FreeSlots != 1 || a.Queued != 2 || a.Deferred != 1 {
		t.Fatalf("capacity and queue: %+v", a)
	}
	if a.Succeeded != 3 || a.Failed != 1 || a.AverageMS == nil || *a.AverageMS != 4000 || len(a.History) != 12 || a.BucketSeconds != 300 {
		t.Fatalf("activity: %+v", a)
	}
	if a.History[11].Succeeded != 2 || a.History[11].Failed != 1 || a.History[9].Succeeded != 1 || a.History[1].Start.Sub(a.History[0].Start) != 5*time.Minute {
		t.Fatal(a.History)
	}
	session, ok := listedSession(view.Sessions, live.sessionID)
	if !ok || session.Runtime == nil || session.Runtime.CPUPercent == nil || *session.Runtime.CPUPercent != 123.5 || session.Runtime.MemoryBytes == nil || *session.Runtime.MemoryBytes != 1048576 {
		t.Fatalf("missing sample: %+v", session)
	}
	stale, _ := listedSession(view.Sessions, offline.sessionID)
	if stale.Runtime == nil || stale.Runtime.CPUPercent != nil || stale.Runtime.MemoryBytes != nil || stale.Runtime.UptimeSeconds != nil {
		t.Fatal("stale session reports live usage")
	}

	exec(`UPDATE worker_sessions SET free_slots=1 WHERE id=$1`, live.sessionID)
	daily := load("24h").Activity
	if daily.FreeSlots != 0 || len(daily.History) != 24 || daily.Succeeded != 4 || daily.Failed != 1 {
		t.Fatalf("daily: %+v", daily)
	}
	exec(`UPDATE worker_sessions SET free_slots=3 WHERE id=$1`, live.sessionID)
	exec(`UPDATE worker_identities SET operator_paused=true WHERE worker_id=$1`, id)
	weekly := load("7d").Activity
	if weekly.FreeSlots != 0 || weekly.BusySlots != 2 || len(weekly.History) != 28 || weekly.Succeeded != 4 || weekly.Failed != 2 {
		t.Fatalf("weekly: %+v", weekly)
	}
}
