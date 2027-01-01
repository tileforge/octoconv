//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/settings"
)

const settingsPath = "/v1/system/settings"

func TestOperatorSettings(t *testing.T) {
	ctx := t.Context()
	pool := isolatedAdminPool(t)
	s := newWorkerAdminServer(pool)
	s.maxUploadByte = 32 << 20
	s.jobsListMaxPageSize = 40
	s.SetAuditLog(audit.NewStore(pool))
	a := adminFixture{Handler: s.Routes(), token: testClientKey}
	const flag = "X-Octoconv-Settings"
	a.call(t, a.token, "GET", settingsPath, "", 404)
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "" {
		t.Fatal("discovery on disabled server")
	}
	store := settings.NewStore(pool)
	s.SetServerSettings(store)
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "v1" {
		t.Fatal("missing discovery")
	}
	read := func() settings.Policy {
		t.Helper()
		rec := a.call(t, a.token, "GET", settingsPath, "", 200)
		var view struct {
			Policy  settings.Policy `json:"policy"`
			Maximum settings.Bounds `json:"maximum"`
			Host    struct {
				Engines []map[string]any `json:"engines"`
			} `json:"host"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		if view.Maximum.UploadMiB != 32 || view.Maximum.PageSize != 40 || view.Maximum.LinkMinutes != 15 || len(view.Host.Engines) != 11 || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
			t.Fatal("wrong bounds or cache headers")
		}
		for _, v := range []string{"API_KEY_SALT", "DATABASE_URL", "S3_SECRET_KEY", "WEBHOOK_SIGNING_SECRET", a.token} {
			if strings.Contains(rec.Body.String(), v) {
				t.Fatal("sensitive response")
			}
		}
		return view.Policy
	}
	start := read()
	if !start.AcceptJobs || start.Revision == uuid.Nil || start.UploadMiB != nil || start.LinkMinutes != nil || start.PageSize != nil {
		t.Fatal("unexpected initial override")
	}
	put := func(body string, status int) { t.Helper(); a.call(t, a.token, "PUT", settingsPath, body, status) }
	body := fmt.Sprintf(`{"revision":"%s","accept_jobs":false,"upload_mib":2,"link_minutes":3,"page_size":7}`, start.Revision)
	for _, bad := range []string{"{}", body + body, strings.Replace(body, "false", "null", 1), strings.Replace(body, "{", `{"extra":true,`, 1), strings.Replace(body, "{", `{"accept_jobs":false,`, 1)} {
		put(bad, 400)
	}
	for _, bad := range []string{strings.Replace(body, ":2,", ":33,", 1), strings.Replace(body, ":3,", ":16,", 1), strings.Replace(body, ":7}", ":41}", 1), strings.Replace(body, ":3,", ":0,", 1)} {
		put(bad, 422)
	}
	put(body, 200)
	put(body, 409)
	current := read()
	if current.AcceptJobs || current.Revision == start.Revision || *current.UploadMiB != 2 || *current.LinkMinutes != 3 || *current.PageSize != 7 {
		t.Fatal("lost settings")
	}
	other, err := settings.NewStore(pool).Read(ctx)
	if err != nil || other.Revision != current.Revision {
		t.Fatal("replica did not observe save")
	}
	encode := func(policy settings.Policy) string { data, _ := json.Marshal(policy); return string(data) }
	put(encode(current), 200)
	events := a.events(t, "category=settings").Events
	if len(events) != 1 || events[0].Action != "settings.changed" || len(events[0].Details.Changes) != 4 {
		t.Fatalf("bad audit: %+v", events)
	}
	reset := settings.Policy{Revision: current.Revision, AcceptJobs: true}
	if _, err := store.Save(audit.Operator(ctx, uuid.New(), "bad\x00name"), reset, s.settingsBounds()); err == nil || read().Revision != current.Revision {
		t.Fatal("change survived failed audit")
	}
	put(encode(reset), 200)
	if read().UploadMiB != nil || !read().AcceptJobs || len(a.events(t, "category=settings").Events) != 2 {
		t.Fatal("failed reset")
	}
	s.operators = nil
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "" {
		t.Fatal("nonoperator discovery")
	}
	for _, method := range []string{"GET", "PUT"} {
		a.call(t, a.token, method, settingsPath, body, 404)
		a.call(t, "", method, settingsPath, body, 401)
	}
}

func TestServerSettingsAffectClientRequests(t *testing.T) {
	pool := isolatedAdminPool(t)
	ctx := t.Context()
	store := settings.NewStore(pool)
	id := uuid.New()
	repo := &repeatRepoFake{fakeRepo: fakeRepo{getJob: &jobs.Job{ID: id, Operation: "convert", Status: jobs.StatusDone, SourceFormat: "png", TargetFormat: "jpg"},
		outputs: []jobs.Output{{Ordinal: 0, Role: "primary", ObjectKey: "result"}, {Ordinal: 1, Role: "preview", ObjectKey: "preview"}}}, inputs: []jobs.Input{{Filename: "source.png", Format: "png", ObjectKey: "source", SizeBytes: 24}}}
	files := &repeatStoreFake{available: true}
	s, resolver := newTestServer(repo, files, &fakeQueue{})
	s.maxUploadByte = 4 << 20
	s.SetCapabilityCatalog(imageCatalog())
	s.SetServerSettings(settings.NewStore(pool))
	repo.getJob.ClientID = resolver.client.ID
	a := adminFixture{Handler: s.Routes(), token: testClientKey}
	initial, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	upload, link, page := 1, 2, 8
	p := settings.Policy{Revision: initial.Revision, UploadMiB: &upload, LinkMinutes: &link, PageSize: &page}
	p, err = store.Save(audit.Operator(ctx, resolver.client.ID, "operator"), p, s.settingsBounds())
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/jobs/" + id.String()
	for _, route := range []string{"/v1/jobs", path + "/repeat"} {
		rec := a.call(t, a.token, "POST", route, `{"target":"webp"}`, 503)
		if rec.Header().Get("Retry-After") != "60" || !strings.Contains(rec.Body.String(), "admission_paused") {
			t.Fatal("missing pause signal")
		}
	}
	if repo.created != nil || files.uploaded || files.reads != 0 || files.probes != 0 {
		t.Fatal("paused work consumed storage")
	}
	a.call(t, a.token, "GET", path, "", 200)
	if len(files.presignTTLs) != 2 || files.presignTTLs[0] != 2*time.Minute || files.presignTTLs[1] != 2*time.Minute {
		t.Fatal("wrong output lifetime")
	}
	a.call(t, a.token, "GET", "/v1/jobs", "", 200)
	if repo.listLimit != 8 {
		t.Fatal("history size not applied")
	}
	a.call(t, a.token, "GET", "/v1/jobs?limit=3", "", 200)
	if repo.listLimit != 3 {
		t.Fatal("explicit limit ignored")
	}
	p.AcceptJobs = true
	if _, err = store.Save(audit.Operator(ctx, resolver.client.ID, "operator"), p, s.settingsBounds()); err != nil {
		t.Fatal(err)
	}
	submit := func(payload []byte, want int) {
		t.Helper()
		body, ct := multipartBody(t, "in.png", "webp", payload)
		req := authed(httptest.NewRequest(http.MethodPost, "/v1/jobs", body))
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("create %d, want %d", rec.Code, want)
		}
	}
	submit(bytes.Repeat([]byte("x"), 1<<20), 413)
	if files.uploaded {
		t.Fatal("oversized request stored")
	}
	submit(pngBytesFixture(), 202)
	if !files.uploaded {
		t.Fatal("new submissions still blocked")
	}
	// A replacement host can have lower limits than the saved override.
	s.maxUploadByte = 1 << 19
	s.presignTTL = time.Minute
	s.jobsListMaxPageSize = 5
	if s.uploadLimit(p) != 1<<19 || s.linkLifetime(p) != time.Minute || s.pageSize(p) != 5 {
		t.Fatal("configuration exceeded startup ceilings")
	}
	// Never silently bypass a policy after a database error.
	if _, err := pool.Exec(context.Background(), "DELETE FROM server_settings"); err != nil {
		t.Fatal(err)
	}
	a.call(t, a.token, "POST", "/v1/jobs", "", 500)
	a.call(t, a.token, "GET", path, "", 500)
}
