//go:build integration

package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/settings"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestOperatorPreviewSettings(t *testing.T) {
	const path = "/v1/system/settings/previews"
	const header = "X-Octoconv-Preview-Settings"
	pool := isolatedAdminPool(t)
	store := settings.NewStore(pool)
	server := newWorkerAdminServer(pool)
	server.SetAuditLog(audit.NewStore(pool))
	server.SetCapabilityCatalog(workerproto.NewRepo(pool))
	a := adminFixture{Handler: server.Routes(), token: testClientKey}
	a.call(t, a.token, "GET", path, "", 404)
	server.SetServerSettings(store)
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(header) != "v1" {
		t.Fatal("missing discovery")
	}
	call := func(method, body string, want int) settings.PreviewPolicy {
		t.Helper()
		route := path
		if method == "POST" {
			route += "/clear"
		}
		resp := a.call(t, a.token, method, route, body, want)
		if want != 200 {
			return settings.PreviewPolicy{}
		}
		var out struct {
			Policy settings.PreviewPolicy
			Cache  previewStats
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil || out.Policy.Revision < 1 || !strings.Contains(resp.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("response %v %s", err, resp.Body)
		}
		return out.Policy
	}
	initial := call("GET", "", 200)
	defaults := settings.DefaultPreviews()
	defaults.Revision = 1
	if initial != defaults {
		t.Fatalf("wrong initial settings: %+v", initial)
	}
	next := initial
	next.Width = 512
	next.Format = "png"
	next.CADMode = "realistic"
	next.CacheMiB = 0
	next.CacheMinutes = 12
	next.CacheEntries = 48
	encode := func(value any) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	body := encode(next)
	for _, bad := range []string{"{}", body + body, strings.Replace(body, "{", `{"width":384,`, 1), strings.Replace(body, "{", `{"extra":false,`, 1), strings.Replace(body, `"cache_mib":0`, `"cache_mib":null`, 1), strings.Replace(body, `"enabled":true`, `"enabled":null`, 1)} {
		call("PUT", bad, 400)
	}
	for _, pair := range [][2]string{{"512", "127"}, {"512", "769"}, {"realistic", "bad"}, {"png", "gif"}, {`"cache_mib":0`, `"cache_mib":257`}, {`"cache_minutes":12`, `"cache_minutes":0`}, {`"cache_entries":48`, `"cache_entries":1025`}} {
		call("PUT", strings.Replace(body, pair[0], pair[1], 1), 422)
	}
	saved := call("PUT", body, 200)
	call("PUT", body, 409)
	if call("PUT", encode(saved), 200) != saved {
		t.Fatal("no-op changed policy")
	}
	next.Revision++
	if next != saved {
		t.Fatalf("saved: %+v", saved)
	}
	clear := fmt.Sprintf(`{"revision":"%d"}`, saved.Revision)
	call("POST", `{"revision":"0"}`, 400)
	call("POST", `{"revision":"2","width":512}`, 400)
	cleared := call("POST", clear, 200)
	call("POST", clear, 409)
	replica, err := settings.NewStore(pool).ReadPreviews(t.Context())
	if err != nil || replica.CacheEpoch != 1 || replica.Revision != cleared.Revision || replica.Width != 512 {
		t.Fatalf("reload %+v %v", replica, err)
	}
	if _, err := store.ClearPreviews(audit.Operator(t.Context(), uuid.New(), "bad\x00actor"), replica.Revision); err == nil {
		t.Fatal("clear survived failed audit")
	}
	after, err := store.ReadPreviews(t.Context())
	if err != nil || after != replica {
		t.Fatal("lost transaction")
	}
	events := a.events(t, "category=settings").Events
	if len(events) != 2 || events[0].Details.Changes[0].Field != "preview_cache_cleared" || len(events[1].Details.Changes) != 6 {
		t.Fatalf("unexpected audit %+v", events)
	}
	server.operators = nil
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(header) != "" {
		t.Fatal("discovery leaked")
	}
	for _, method := range []string{"GET", "PUT", "POST"} {
		call(method, body, 404)
		route := path
		if method == "POST" {
			route += "/clear"
		}
		a.call(t, "", method, route, body, 401)
	}
	raw := a.call(t, a.token, "GET", "/v1/capabilities", "", 200).Body.String()
	if !strings.Contains(raw, `"cad_mode":"realistic"`) || strings.Contains(raw, "cache_mib") || strings.Contains(raw, "cache_entries") {
		t.Fatalf("wrong public settings %s", raw)
	}
}

func TestPreviewPolicyDuringRendering(t *testing.T) {
	pool := isolatedAdminPool(t)
	store := settings.NewStore(pool)
	srv, repo, _, item := previewFixture(t)
	srv.SetServerSettings(store)
	h := srv.Routes()
	get := func(query string, code int) {
		t.Helper()
		rec := previewRequest(h, item.ID, query)
		if rec.Code != code {
			t.Fatalf("got %d want %d %s", rec.Code, code, rec.Body)
		}
	}
	p, err := store.ReadPreviews(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	get("?wait=0", 202)
	calls := repo.preAdmitCalls
	p, err = store.ClearPreviews(t.Context(), p.Revision)
	if err != nil {
		t.Fatal(err)
	}
	get("?wait=0", 200)
	get("", 200)
	if calls != repo.preAdmitCalls {
		t.Fatal("pending job was resubmitted after clear")
	}
	_, stats := srv.previews.snapshot(p, time.Now())
	if stats.Entries != 1 || stats.Hits != 1 || stats.Misses != 1 || stats.Bytes == 0 || stats.Variants != 1 {
		t.Fatalf("bad cache stats %+v", stats)
	}
	p.CacheMiB = 0
	p, err = store.SavePreviews(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	get("", 200)
	_, stats = srv.previews.snapshot(p, time.Now())
	if stats.Bytes != 0 || stats.Variants != 0 || repo.preAdmitCalls != calls {
		t.Fatal("memory disabled")
	}
	p.Enabled = false
	p, err = store.SavePreviews(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	get("", 404)
	if calls != repo.preAdmitCalls {
		t.Fatal("disabled previews created a job")
	}
	p.Enabled = true
	p.CacheMiB = 1
	p, err = store.SavePreviews(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	get("", 200)
	if calls == repo.preAdmitCalls {
		t.Fatal("served disabled generation")
	}
	if _, err = store.ClearPreviews(t.Context(), p.Revision); err != nil {
		t.Fatal(err)
	}
	calls = repo.preAdmitCalls
	get("", 200)
	if calls == repo.preAdmitCalls {
		t.Fatal("other replica did not apply clear")
	}
}
