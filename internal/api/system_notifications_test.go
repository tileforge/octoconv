//go:build integration

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/notifications"
)

type notificationStorage struct{ down bool }

func (p *notificationStorage) CheckBucket(ctx context.Context) error {
	if p.down {
		return errors.New("hidden storage error")
	}
	return nil
}

const inboxPath = "/v1/system/notifications"

func TestNotificationLifecycle(t *testing.T) {
	ctx := t.Context()
	pool := isolatedAdminPool(t)
	server := newWorkerAdminServer(pool)
	server.SetAuditLog(audit.NewStore(pool))
	a := adminFixture{Handler: server.Routes(), token: testClientKey}
	actor := server.resolver.(*fakeResolver).client.ID
	other := uuid.New()
	operators := map[uuid.UUID]struct{}{actor: {}, other: {}}
	store := notifications.New(pool, operators)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO clients(id,name)VALUES($1,'First'),($2,'Other')`, actor, other)
	a.call(t, a.token, "GET", inboxPath, "", 404)
	server.SetNotifications(store)
	const flag = "X-Octoconv-Notifications"
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "v1" {
		t.Fatal("discovery")
	}
	id, capability := insertListedWorker(t, pool)
	var offline int
	store.SetOfflineObserver(func(engine, cap string) {
		offline++
		var committed bool
		err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM notification_incidents WHERE worker_id=$1 AND kind='offline' AND opened_at IS NOT NULL AND closed_at IS NULL)`, id).Scan(&committed)
		if err != nil || !committed || engine != "image" || cap != capability {
			t.Fatalf("offline callback before commit or for wrong engine: %v", err)
		}
	})
	bucket := &notificationStorage{}
	scan := func() {
		t.Helper()
		exec(`UPDATE notification_rules SET checked_at=NULL`)
		if err := store.Scan(ctx, bucket); err != nil {
			t.Fatal(err)
		}
	}
	page := func(query string) notifications.Page {
		t.Helper()
		var p notifications.Page
		res := a.call(t, a.token, "GET", inboxPath+query, "", 200)
		if !strings.Contains(res.Header().Get("Cache-Control"), "no-store") || strings.Contains(res.Body.String(), "hidden") || json.Unmarshal(res.Body.Bytes(), &p) != nil || p.Items == nil {
			t.Fatalf("invalid or unsafe feed")
		}
		return p
	}
	scan()
	if p := page(""); p.All != 0 || p.Checked == nil || offline != 0 {
		t.Fatal("pending period missing")
	}
	exec(`UPDATE notification_incidents SET started_at=now()-interval '2 minutes'`)
	scan()
	open := page("")
	if open.Active != 1 || open.Unread != 1 || open.Items[0].Kind != "offline" || offline != 1 {
		t.Fatalf("wrong incident %+v", open)
	}
	first := open.Items[0]
	act := func(action string, item notifications.Incident, code int) {
		t.Helper()
		a.call(t, a.token, "POST", inboxPath+"/"+item.ID.String(), fmt.Sprintf(`{"action":"%s","version":"%s","assignment":"%s"}`, action, item.Version, item.Assignment), code)
	}
	act("claim", first, 204)
	act("claim", first, 409)
	exec(`INSERT INTO jobs(operation,engine,status,capability_id,capability_version,dispatch_owner,protocol_deadline)
  VALUES('convert','image','queued',$1,1,'protocol',now()+interval '1 hour')`, capability)
	scan()
	p := page("")
	if p.All != 1 || p.Unread != 0 || p.Items[0].Sample.Queued != 1 || !p.Items[0].Mine || p.Items[0].Owner != "First" || p.Items[0].Version != first.Version || offline != 1 {
		t.Fatalf("did not group %+v", p)
	}
	otherPage, err := store.List(ctx, other, notifications.Filter{Limit: 25})
	if err != nil || otherPage.Unread != 1 || otherPage.Items[0].Mine {
		t.Fatal("read state leaked")
	}
	num, _ := strconv.ParseInt(first.Version, 10, 64)
	if err = store.Act(ctx, other, first.ID, num, "release", p.Items[0].Assignment); !errors.Is(err, notifications.ErrChanged) {
		t.Fatal("another operator released the claim")
	}
	act("release", p.Items[0], 204)
	act("claim", page("").Items[0], 204)
	act("release", p.Items[0], 409)
	// Recreating Core without the old operator grant allows takeover.
	replacement := notifications.New(pool, map[uuid.UUID]struct{}{other: {}})
	next, err := replacement.List(ctx, other, notifications.Filter{Limit: 25})
	if err != nil || !next.Items[0].Claimable {
		t.Fatal("lost owner blocks takeover")
	}
	if err = replacement.Act(audit.Operator(ctx, other, "Other"), other, first.ID, num, "claim", next.Items[0].Assignment); err != nil {
		t.Fatal(err)
	}
	act("release", page("").Items[0], 409)
	act("unread", first, 204)
	if len(page("?state=unread").Items) != 1 {
		t.Fatal("missing unread")
	}
	act("read", first, 204)
	insertListedSession(t, pool, id, "20 seconds", "2 seconds")
	scan()
	act("claim", first, 409)
	act("read", first, 409)
	a.call(t, a.token, "POST", inboxPath+"/read-all", fmt.Sprintf(`{"through":"%s"}`, first.Version), 204)
	p = page("?state=closed&source=workers")
	if p.All != 1 || p.Active != 0 || p.Unread != 1 || len(p.Items) != 1 || p.Items[0].ID != first.ID || p.Items[0].Reason != "recovered" {
		t.Fatalf("missing recovery: %+v", p)
	}
	bucket.down = true
	scan()
	exec(`UPDATE notification_incidents SET started_at=now()-interval '5 minutes' WHERE opened_at IS NULL`)
	scan()
	p = page("?limit=1")
	if p.All != 2 || p.Next == nil || p.Items[0].Kind != "storage" {
		t.Fatalf("bad storage incident %+v", p)
	}
	if len(page("?cursor="+*p.Next).Items) != 1 || len(page("?source=workers&state=active").Items) != 0 {
		t.Fatal("wrong page")
	}
	a.call(t, a.token, "POST", inboxPath+"/read-all", fmt.Sprintf(`{"through":"%s"}`, p.Latest), 204)
	if page("").Unread != 0 {
		t.Fatal("mark all failed")
	}
	bucket.down = false
	scan()
	if page("").Unread != 1 {
		t.Fatal("recovery did not update inbox")
	}
	for _, q := range []string{"?state=unknown", "?source=jobs", "?cursor=-1", "?limit=0", "?limit=51", "?limit=1&limit=1", "?extra=1"} {
		a.call(t, a.token, "GET", inboxPath+q, "", 422)
	}
	ruleURL := inboxPath + "/rules"
	body := a.call(t, a.token, "GET", ruleURL, "", 200).Body.String()
	a.call(t, a.token, "PUT", ruleURL, strings.Replace(body, `"cpu_percent":90`, `"cpu_percent":null`, 1), 422)
	a.call(t, a.token, "PUT", ruleURL, strings.Replace(body, `"cpu_percent":90`, `"cpu_percent":90,"cpu_percent":1`, 1), 400)
	changed := strings.Replace(body, `"offline_minutes":1`, `"offline_minutes":3`, 1)
	a.call(t, a.token, "PUT", ruleURL, changed, 200)
	a.call(t, a.token, "PUT", ruleURL, body, 409)
	if len(a.events(t, "").Events) != 0 || len(a.events(t, "include=notifications").Events) != 5 {
		t.Fatal("notification audit needs explicit opt-in")
	}
	if events := a.events(t, "category=notifications").Events; len(events) != 5 || events[0].Action != "notifications.rules" {
		t.Fatalf("bad audit %+v", events)
	}
	exec(`UPDATE notification_incidents SET closed_at=now()-interval '31 days' WHERE id=$1`, first.ID)
	if err := notifications.New(pool, nil).Expire(ctx); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notification_reads WHERE incident_id=$1`, first.ID).Scan(&left); err != nil || left != 0 || page("").All != 1 {
		t.Fatal("cleanup without operator grants must remove only expired events and their markers")
	}
	server.operators = nil
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "" {
		t.Fatal("nonoperator discovery")
	}
	for _, r := range [][2]string{{"GET", ""}, {"GET", "/rules"}, {"PUT", "/rules"}, {"POST", "/read-all"}, {"POST", "/" + first.ID.String()}} {
		a.call(t, a.token, r[0], inboxPath+r[1], "{}", 404)
		a.call(t, "", r[0], inboxPath+r[1], "{}", 401)
	}
}

func TestNotificationSignals(t *testing.T) {
	pool := isolatedAdminPool(t)
	ctx := t.Context()
	store := notifications.New(pool, nil)
	id, capability := insertListedWorker(t, pool)
	insertListedSession(t, pool, id, "10 minutes", "1 second")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE notification_rules SET certificate_days=14`)
	exec(`UPDATE worker_sessions SET cert_expires_at=now()+interval '2 days'`)
	exec(`INSERT INTO worker_usage_minutes(minute,worker_id,cpu_percent)
 SELECT date_trunc('minute',now())-i*interval '1 minute',$1,99 FROM generate_series(0,5)i`, id)
	exec(`INSERT INTO jobs(operation,engine,status,capability_id,capability_version,dispatch_owner,protocol_deadline,created_at,finished_at)
 SELECT 'convert','image',CASE WHEN i<3 THEN 'failed' ELSE 'done' END,$1,1,'protocol',now()+interval '1 hour',now()-interval '20 minutes',now()-interval '1 minute'
 FROM generate_series(1,6)i`, capability)
	exec(`INSERT INTO jobs(operation,engine,status,capability_id,capability_version,dispatch_owner,protocol_deadline,created_at,queue_paused)
 VALUES('convert','image','queued',$1,1,'protocol',now()+interval '1 hour',now()-interval '20 minutes',true)`, capability)
	scan := func(want int) {
		t.Helper()
		exec(`UPDATE notification_rules SET checked_at=NULL`)
		if err := store.Scan(ctx, &notificationStorage{}); err != nil {
			t.Fatal(err)
		}
		p, err := store.List(ctx, uuid.New(), notifications.Filter{Limit: 25})
		if err != nil || p.Active != want {
			t.Fatalf("want %d: %+v %v", want, p, err)
		}
	}
	scan(3)
	exec(`UPDATE jobs SET queue_paused=false WHERE status='queued'`)
	scan(3)
	exec(`UPDATE jobs SET queued_since=now()-interval '7 minutes' WHERE status='queued'`)
	scan(4)
	exec(`UPDATE jobs SET not_before=now()+interval '5 minutes' WHERE status='queued'`)
	scan(3)
	exec(`UPDATE notification_rules SET error_percent=0`)
	scan(2)
	exec(`UPDATE worker_identities SET operator_paused=true`)
	scan(0)
	exec(`UPDATE worker_sessions SET closed_at=now()`)
	exec(`UPDATE notification_rules SET offline_minutes=0`)
	exec(`UPDATE worker_identities SET operator_paused=false`)
	scan(0)
}
