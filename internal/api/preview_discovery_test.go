package api

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestPreviewDiscovery(t *testing.T) {
	for _, mode := range []string{"approved", "disabled", "over budget"} {
		srv, _ := newTestServer(&fakeRepo{}, &fakeStorage{}, &fakeQueue{})
		m := workerproto.Match{CapabilityID: "octoconv.render.image", CapabilityVersion: 1, ClientOperation: "render", LegacyOperation: "render", LegacyEngine: "image"}
		srv.SetCapabilityCatalog(testPreviews{&fakeCatalog{match: m, found: mode != "disabled"}})
		if mode == "over budget" {
			srv.engineTimeouts["image"] = time.Hour
		}
		rec := httptest.NewRecorder()
		srv.Routes().ServeHTTP(rec, authed(httptest.NewRequest("GET", "/v1/formats", nil)))
		var listing struct {
			Operations map[string]map[string]engineFormats
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil {
			t.Fatal(err)
		}
		render := listing.Operations["render"]
		want := mode == "approved"
		if (len(render["image"].Pairs) > 0) != want || len(render["cad"].Pairs) == 0 || len(render["ocr"].Pairs) > 0 {
			t.Fatalf("%s: %+v", mode, render)
		}
		status, raw := doInspect(t, srv, "in.png", pngBytesFixture())
		var report inspectResponse
		if status != 200 || json.Unmarshal(raw, &report) != nil {
			t.Fatalf("inspection: %d %s", status, raw)
		}
		got := false
		for _, o := range report.Operations {
			if o.Operation == "render" && o.Engine == "image" && o.Target == "png" {
				got = true
			}
		}
		if got != want {
			t.Fatalf("%s inspection preview: %v", mode, got)
		}
	}
}

func TestPreviewStatus(t *testing.T) {
	repo := &fakeRepo{}
	srv, resolver := newTestServer(repo, &fakeStorage{}, &fakeQueue{})
	for _, tc := range []struct {
		op, engine       string
		extraction, want bool
	}{
		{"convert", "image", false, false}, {"render", "image", false, true},
		{"render", "archive", false, false}, {"render", "image", true, false},
	} {
		op := tc.op
		id := uuid.New()
		repo.getJob = &jobs.Job{ID: id, ClientID: resolver.client.ID, Operation: op, Engine: tc.engine, SourceFormat: "png", TargetFormat: "png", Status: jobs.StatusActive}
		if tc.extraction {
			repo.getJob.Opts = map[string]any{"archive_extraction": map[string]any{}}
		}
		rec := httptest.NewRecorder()
		srv.Routes().ServeHTTP(rec, authed(httptest.NewRequest("GET", "/v1/jobs/"+id.String(), nil)))
		var body map[string]any
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &body) != nil || (body["operation"] == "render") != tc.want {
			t.Fatalf("%s: %s", op, rec.Body.String())
		}
	}
}

func TestPreviewExtractionOptions(t *testing.T) {
	for _, opts := range []string{"", "{}", " { } ", "null", `{"language":"eng"}`, `[]`} {
		got, refusal := normalizePairOpts("ocr", "render", "pdf", "png", opts)
		valid := opts == "" || opts == "{}" || opts == " { } "
		if valid != (refusal == nil) || len(got) != 0 {
			t.Fatalf("preview opts %q: %#v %#v", opts, got, refusal)
		}
	}
}
