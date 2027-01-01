package api

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestStoryboardAdmission(t *testing.T) {
	for _, tc := range []struct {
		name, opts string
		status     int
	}{
		{"scene", `{"selection":"scene","rows":2,"columns":3,"width":800,"timestamps":false}`, 202},
		{"automatic", `{"selection":"auto"}`, 202},
		{"defaults", "", 202},
		{"no approval", "", 422}, {"legacy", "", 422}, {"wrong version", "", 422}, {"budget", "", 422},
		{"invalid", `{"rows":0}`, 422}, {"unrelated", `{"timecode":10}`, 422}, {"duplicate", `{"width":640,"width":800}`, 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			match := workerproto.Match{CapabilityID: workerproto.StoryboardCapability, CapabilityVersion: 1,
				ClientOperation: convert.OperationStoryboard, LegacyOperation: convert.OperationStoryboard, LegacyEngine: convert.EngineAV,
				ParameterSchema: []byte("{}")}
			switch tc.name {
			case "legacy":
				match.LegacyOperation = "convert"
			case "wrong version":
				match.CapabilityVersion++
			case "budget":
				srv.engineTimeouts["av"] = time.Hour
			}
			srv.SetCapabilityCatalog(&fakeCatalog{match: match, found: tc.name != "no approval"})
			var buf bytes.Buffer
			form := multipart.NewWriter(&buf)
			file, err := form.CreateFormFile("file", "demo.mp4")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = file.Write(mp4BytesFixture()); err != nil {
				t.Fatal(err)
			}
			for k, v := range map[string]string{"operation": "storyboard", "target": "webp", "opts": tc.opts} {
				if err = form.WriteField(k, v); err != nil {
					t.Fatal(err)
				}
			}
			if err = form.Close(); err != nil {
				t.Fatal(err)
			}
			r := authed(httptest.NewRequest("POST", "/v1/jobs", &buf))
			r.Header.Set("Content-Type", form.FormDataContentType())
			w := httptest.NewRecorder()
			srv.Routes().ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if tc.status != 202 {
				assertNoUploadOrEnqueue(t, repo, store, q)
				return
			}
			j := repo.created
			if j == nil || j.Operation != "storyboard" || j.CapabilityID != match.CapabilityID || j.DispatchOwner != "protocol" || j.Engine != "av" || q.enqueueCalls != 0 {
				t.Fatalf("unexpected job %+v", j)
			}
			if tc.name == "scene" && j.Opts["timestamps"] != false {
				t.Fatal("lost explicit false")
			}
			res := httptest.NewRecorder()
			srv.Routes().ServeHTTP(res, authed(httptest.NewRequest("GET", "/v1/formats", nil)))
			var formats struct {
				Operations map[string]map[string]engineFormats
			}
			if json.Unmarshal(res.Body.Bytes(), &formats) != nil || len(formats.Operations["storyboard"]["av"].Pairs) != 15 {
				t.Fatal("missing storyboard formats")
			}
		})
	}
}

func TestStoryboardStatusOptIn(t *testing.T) {
	repo := &fakeRepo{}
	srv, resolver := newTestServer(repo, &fakeStorage{}, &fakeQueue{})
	id := uuid.New()
	repo.getJob = &jobs.Job{ID: id, ClientID: resolver.client.ID, Status: jobs.StatusQueued,
		Engine: convert.EngineAV, SourceFormat: "mp4", TargetFormat: "png"}
	for _, tc := range []struct {
		op, query string
		want      any
	}{
		{"storyboard", "", nil},
		{"storyboard", "?include=other", nil},
		{"storyboard", "?include=operation", "storyboard"},
		{"render", "", "render"},
		{"render", "?include=operation", "render"},
		{"convert", "?include=operation", nil},
	} {
		repo.getJob.Operation = tc.op
		res := httptest.NewRecorder()
		srv.Routes().ServeHTTP(res, authed(httptest.NewRequest("GET", "/v1/jobs/"+id.String()+tc.query, nil)))
		var result map[string]any
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &result) != nil {
			t.Fatalf("status %d: %s", res.Code, res.Body)
		}
		if got, ok := result["operation"]; got != tc.want || ok != (tc.want != nil) {
			t.Errorf("operation %s with query %q: got %v (present %t), want %v", tc.op, tc.query, got, ok, tc.want)
		}
	}
}

func TestArchiveStoryboardAdmission(t *testing.T) {
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	srv, _ := newTestServer(repo, store, q)
	srv.SetCapabilityCatalog(&fakeCatalog{allow: func(op, from, to string) (workerproto.Match, bool) {
		if op == convert.OperationArchive && from == "files" && to == "zip" {
			return archiveMatch(t), true
		}
		if op == convert.OperationStoryboard && from == "mp4" && to == "webp" {
			return manifestMatch(t, "../../cmd/standalone/manifests/manifest-av-storyboard.json"), true
		}
		return workerproto.Match{}, false
	}})
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	mustWriteZipEntry(t, zw, "video/clip.mp4", string(mp4BytesFixture()))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	body, ct := multipartFields(t, "videos.zip", buf.Bytes(), map[string]string{
		"operation": "storyboard", "source": "mp4", "target": "webp", "opts": `{"selection":"auto","timestamps":false}`,
	})
	req := authed(httptest.NewRequest("POST", "/v1/jobs", body))
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rec, req)
	if rec.Code != 202 || repo.created == nil || repo.created.CapabilityID != "octoconv.archive.zip" {
		t.Fatalf("status %d, job %+v: %s", rec.Code, repo.created, rec.Body)
	}
	ex, ok := repo.created.Opts["archive_extraction"].(map[string]any)
	if !ok || ex["operation"] != convert.OperationStoryboard || ex["pair_capability_id"] != workerproto.StoryboardCapability {
		t.Fatalf("extraction %#v", ex)
	}
	opts, ok := ex["opts"].(map[string]any)
	if !ok || opts["selection"] != "auto" || opts["timestamps"] != false {
		t.Fatalf("storyboard options %#v", opts)
	}
}
