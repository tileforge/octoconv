package api

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestRepairAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, source, target, opts string
		status                     int
	}{
		{"default", "stl", "stl", "", 202},
		{"opt in", "stl", "stl", `{"fill_holes":true}`, 202},
		{"explicit false", "stl", "stl", `{"fill_holes":false}`, 202},
		{"repeated flag", "stl", "stl", `{"fill_holes":true,"fill_holes":false}`, 422},
		{"string", "stl", "stl", `{"fill_holes":"true"}`, 422},
		{"null", "stl", "stl", `{"fill_holes":null}`, 422},
		{"render options", "stl", "stl", `{"quality":"fine"}`, 422},
		{"wrong target", "stl", "png", "", 422},
		{"wrong source", "step", "stl", "", 422},
		{"wrong worker", "stl", "stl", "", 422},
		{"unavailable", "stl", "stl", "", 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			m := workerproto.Match{CapabilityID: workerproto.RepairCapability, CapabilityVersion: 1, ClientOperation: "repair", LegacyOperation: "repair", LegacyEngine: "cad", ParameterSchema: []byte("{}")}
			if tc.name == "wrong worker" {
				m.CapabilityID = "octoconv.convert.cad"
			}
			srv.SetCapabilityCatalog(&fakeCatalog{match: m, found: tc.name != "unavailable"})
			b := meshSTL([][3]int{{0, 1, 2}, {0, 2, 3}, {0, 3, 1}, {1, 3, 2}})
			if tc.source == "step" {
				b = readCADFixture(t, "public/LM8UU.step")
			}
			body, ct := multipartFields(t, "part."+tc.source, b, map[string]string{"operation": "repair", "target": tc.target, "opts": tc.opts})
			r := authed(httptest.NewRequest("POST", "/v1/jobs", body))
			r.Header.Set("Content-Type", ct)
			w := httptest.NewRecorder()
			srv.Routes().ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("got %d: %s", w.Code, w.Body)
			}
			if tc.status != 202 {
				assertNoUploadOrEnqueue(t, repo, store, q)
				return
			}
			job := repo.created
			if job == nil || job.DispatchOwner != "protocol" || job.CapabilityID != m.CapabilityID || job.Operation != workerproto.RepairOperation || len(job.Inputs) != 1 || job.Inputs[0].Format != "stl" {
				t.Fatalf("bad repair job: %+v", job)
			}
		})
	}
}

func TestRepairRefusesArchiveBeforeUpload(t *testing.T) {
	t.Parallel()
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	srv, _ := newTestServer(repo, store, q)
	// Keep both workers within the file-link budget so it cannot mask the rejection.
	srv.engineTimeouts = map[string]time.Duration{convert.EngineCAD: 300 * time.Second, convert.EngineArchive: 120 * time.Second}
	srv.SetCapabilityCatalog(&fakeCatalog{allow: func(op, from, to string) (workerproto.Match, bool) {
		if op == convert.OperationArchive && from == "files" && to == "zip" {
			return archiveMatch(t), true
		}
		if op == workerproto.RepairOperation && workerproto.RepairPair(from, to) {
			return workerproto.Match{CapabilityID: workerproto.RepairCapability, CapabilityVersion: 1, ClientOperation: op, LegacyOperation: op, LegacyEngine: convert.EngineCAD, ParameterSchema: []byte("{}")}, true
		}
		return workerproto.Match{}, false
	}})
	body, ct := multipartFields(t, "part.zip", bareZipFixture(t), map[string]string{"operation": "repair", "source": "stl", "target": "stl"})
	r := authed(httptest.NewRequest("POST", "/v1/jobs", body))
	r.Header.Set("Content-Type", ct)
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, r)
	if w.Code != 422 {
		t.Fatalf("got %d, expected 422", w.Code)
	}
	assertNoUploadOrEnqueue(t, repo, store, q)
}
