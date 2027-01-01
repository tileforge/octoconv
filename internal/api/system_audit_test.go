//go:build integration

package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/auth"
)

const auditPath = "/v1/system/audit"

func (a adminFixture) events(t *testing.T, filter string) audit.Page {
	t.Helper()
	rec := a.call(t, a.token, "GET", auditPath+"?"+filter, "", 200)
	if !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("cacheable audit log")
	}
	var p audit.Page
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || p.Events == nil {
		t.Fatalf("invalid events: %v", err)
	}
	return p
}

func TestAuditClientLifecycle(t *testing.T) {
	a := setupClientAdmin(t)
	c := a.issue(t, clientPath, "Factory-"+uuid.NewString())
	path := clientPath + "/" + c.Client.String()
	key := a.issue(t, path+"/keys", "private-label")
	a.call(t, a.token, "POST", path+"/keys", `{"name":"private-label"}`, 409)
	for range 2 {
		a.call(t, a.token, "DELETE", path+"/keys/"+key.Key, "", 204)
		a.call(t, a.token, "PUT", path+"/access", `{"enabled":false}`, 204)
	}
	a.call(t, a.token, "PUT", path+"/access", `{"enabled":true}`, 204)
	filter := "actor_id=" + a.operator.String() + "&target_id=" + c.Client.String()
	page := a.events(t, filter)
	want := []string{"client.enabled", "client.disabled", "key.revoked", "key.issued", "client.created"}
	if len(page.Events) != len(want) {
		t.Fatalf("got %d events", len(page.Events))
	}
	for i, e := range page.Events {
		if e.Action != want[i] || e.ActorID == nil || *e.ActorID != a.operator || e.Source != "api" || e.ActorName != "operator" || e.TargetID == nil || *e.TargetID != c.Client || e.Time.IsZero() {
			t.Fatalf("unexpected event at %d", i)
		}
	}
	if k := page.Events[2].Details.KeyID; k == nil || k.String() != key.Key {
		t.Fatal("wrong public key ID")
	}
	raw := a.call(t, a.token, "GET", auditPath+"?"+filter, "", 200).Body.String()
	for _, token := range []string{a.token, c.Secret, key.Secret, "private-label", "key_hash", "api_key", "Authorization"} {
		if strings.Contains(raw, token) || strings.Contains(raw, auth.HashKey(a.salt, token)) {
			t.Fatal("secret or private field disclosed")
		}
	}
	first := a.events(t, filter+"&limit=2&period=7d")
	if first.NextCursor == nil || len(first.Events) != 2 {
		t.Fatal("missing cursor")
	}
	a.call(t, a.token, "PUT", path+"/access", `{"enabled":false}`, 204)
	rest := a.events(t, filter+"&cursor="+*first.NextCursor)
	if len(rest.Events) != 3 || rest.Events[0].ID != page.Events[2].ID || rest.NextCursor != nil {
		t.Fatal("unstable cursor")
	}
	if len(a.events(t, filter+"&category=key&q=factory").Events) != 2 || len(a.events(t, filter+"&source=cli").Events) != 0 {
		t.Fatal("filters not applied")
	}
}

func TestAuditAccessAndFilters(t *testing.T) {
	a := setupClientAdmin(t)
	c := a.issue(t, clientPath, "Other client")
	a.call(t, "", "GET", auditPath, "", 401)
	a.call(t, c.Secret, "GET", auditPath, "", 404)
	const flag = "X-Octoconv-Audit"
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "v1" || a.call(t, c.Secret, "GET", "/v1/formats", "", 200).Header().Get(flag) != "" {
		t.Fatal("capability leak")
	}
	for _, q := range []string{"actor_id=bad", "target_id=bad", "source=wrong", "category=other", "period=5d", "limit=0", "limit=101", "cursor=-1", "limit=1&limit=2", "extra=1", "q=%00", "q=" + strings.Repeat("x", 257)} {
		a.call(t, a.token, "GET", auditPath+"?"+q, "", 422)
	}
	if p := a.events(t, "target_id="+uuid.NewString()); len(p.Events) != 0 || p.NextCursor != nil {
		t.Fatal("non-empty result")
	}
}
