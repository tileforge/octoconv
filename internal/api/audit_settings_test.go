//go:build integration

package api

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/audit"
)

func TestAuditLimitChangesAndRollback(t *testing.T) {
	a := setupClientAdmin(t)
	c := a.issue(t, clientPath, "Limits")
	path := clientPath + "/" + c.Client.String() + "/limits"
	filter := "target_id=" + c.Client.String() + "&category=limits"
	view := a.limits(t, path)
	zero := 0
	largest := "9223372036854775807"
	view.Limits[0].Concurrent = &zero
	view.Limits[0].DailyBytes = &largest
	view.Mode = "enforce"
	body := limitsBody(t, view)
	a.call(t, a.token, "PUT", path, body, 204)
	a.call(t, a.token, "PUT", path, body, 409)
	current := a.limits(t, path)
	a.call(t, a.token, "PUT", path, limitsBody(t, current), 204)
	events := a.events(t, filter).Events
	if len(events) != 2 || events[0].Action != "limits.mode" || events[1].Action != "limits.changed" {
		t.Fatal("missing or duplicate changes")
	}
	change := events[1].Details
	if change.Engine != view.Limits[0].Engine || len(change.Changes) != 2 || change.Changes[0].Before != nil || *change.Changes[0].After != "0" || *change.Changes[1].After != largest {
		t.Fatal("numeric precision lost")
	}
	// A NUL in actor_name forces PostgreSQL to reject the audit insert after
	// the mutation. Both the user-visible row and the log must roll back.
	bad := audit.Operator(t.Context(), a.operator, "invalid\x00name")
	if err := a.repo.SetEnabled(bad, c.Client, false); err == nil {
		t.Fatal("audit insert should have failed")
	}
	a.call(t, c.Secret, "GET", "/v1/formats", "", 200)
	if len(a.events(t, "target_id="+c.Client.String()).Events) != 3 {
		t.Fatal("rolled back change persisted")
	}
	cli := audit.CLI(t.Context())
	if err := a.repo.ClearLimit(cli, c.Client, change.Engine); err != nil {
		t.Fatal(err)
	}
	if err := a.repo.SetEnforcementMode(cli, c.Client, "observe"); err != nil {
		t.Fatal(err)
	}
	events = a.events(t, filter+"&source=cli").Events
	if len(events) != 2 || events[1].ActorID != nil || *events[1].Details.Changes[0].Before != "0" || events[1].Details.Changes[0].After != nil {
		t.Fatal("incorrect CLI change")
	}
}

func TestAuditWorkersAndPresets(t *testing.T) {
	a := setupClientAdmin(t)
	pool := workerAdminPool(t)
	id, capability := insertListedWorker(t, pool)
	insertListedSession(t, pool, id, "2 seconds", "1 second")
	path := "/v1/system/workers/" + id.String()
	for range 2 {
		a.call(t, a.token, "POST", path+"/disable", "", 204)
	}
	a.call(t, a.token, "POST", path+"/enable", "", 204)
	for range 2 {
		a.call(t, a.token, "POST", path+"/drain", "", 200)
	}
	events := a.events(t, "category=worker&target_id="+id.String()).Events
	if len(events) != 3 || events[0].Details.Sessions != 1 || events[1].Action != "worker.resumed" || events[2].TargetName != capability {
		t.Fatalf("invalid worker history: %+v", events)
	}
	name := "audit" + uuid.NewString()[:8]
	path = "/v1/system/presets"
	a.call(t, a.token, "POST", path, `{"name":"`+name+`","target_format":"webp","description":"private-note"}`, 201)
	a.call(t, a.token, "PUT", path+"/"+name, `{"target_format":"avif"}`, 200)
	a.call(t, a.token, "DELETE", path+"/"+name, "", 200)
	filter := "actor_id=" + a.operator.String() + "&category=preset"
	events = a.events(t, filter).Events
	if len(events) != 3 || events[0].Action != "preset.deactivated" || events[1].Details.Version != 2 || events[2].TargetName != name {
		t.Fatalf("invalid preset history: %+v", events)
	}
	if strings.Contains(a.call(t, a.token, "GET", auditPath+"?"+filter, "", 200).Body.String(), "private-note") {
		t.Fatal("leaked preset contents")
	}
}
