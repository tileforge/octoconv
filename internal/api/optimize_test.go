package api

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func optimizeMatch(engine string) workerproto.Match {
	id := workerproto.OptimizeImageCapability
	if engine == "document" {
		id = workerproto.OptimizeDocumentCapability
	}
	return workerproto.Match{CapabilityID: id, CapabilityVersion: 1, ClientOperation: "optimize", LegacyOperation: "optimize", LegacyEngine: engine, ParameterSchema: []byte("{}")}
}

func TestOptimizeAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, ext, target, engine, opts string
		data                            []byte
		code                            int
	}{
		{"lossless", "png", "png", "image", "", pngBytesFixture(), 202},
		{"quality", "jpeg", "jpg", "image", `{"mode":"lossy","quality":82}`, jfifJPEG(t), 202},
		{"document", "pdf", "pdf", "document", `{"mode":"lossy"}`, pdfBytesFixture(), 202},
		{"other worker", "pdf", "pdf", "image", "", pdfBytesFixture(), 422},
		{"unavailable", "jpg", "jpg", "image", "", jfifJPEG(t), 422},
		{"format change", "png", "webp", "image", "", pngBytesFixture(), 422},
		{"wrong content", "png", "png", "image", "", pdfBytesFixture(), 422},
		{"implicit loss", "jpg", "jpg", "image", `{"quality":50}`, jfifJPEG(t), 422},
		{"wrong option", "pdf", "pdf", "document", `{"quality":70}`, pdfBytesFixture(), 422},
		{"palette", "png", "png", "image", `{"mode":"lossy"}`, pngBytesFixture(), 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			s, _ := newTestServer(repo, store, q)
			m := optimizeMatch(tc.engine)
			s.SetCapabilityCatalog(&fakeCatalog{match: m, found: tc.name != "unavailable"})
			body, ct := multipartFields(t, "file."+tc.ext, tc.data, map[string]string{"operation": "optimize", "target": tc.target, "opts": tc.opts})
			req := authed(httptest.NewRequest("POST", "/v1/jobs", body))
			req.Header.Set("Content-Type", ct)
			w := httptest.NewRecorder()
			s.Routes().ServeHTTP(w, req)
			if w.Code != tc.code {
				t.Fatalf("got %d: %s", w.Code, w.Body)
			}
			if w.Code != 202 {
				assertNoUploadOrEnqueue(t, repo, store, q)
				return
			}
			if j := repo.created; j == nil || j.SourceFormat != tc.target || j.Operation != "optimize" || j.Engine != tc.engine || j.DispatchOwner != "protocol" || j.CapabilityID != m.CapabilityID {
				t.Fatalf("bad route %+v", j)
			}
		})
	}
}

func TestOptimizeDetails(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	repo := &repeatRepoFake{inputs: []jobs.Input{{SizeBytes: 100}}}
	s, resolver := newTestServer(repo, &fakeStorage{presigned: "https://example/download"}, &fakeQueue{})
	repo.getJob = &jobs.Job{ID: id, ClientID: resolver.client.ID, Engine: "image", Operation: "optimize", SourceFormat: "png", TargetFormat: "png", Status: jobs.StatusDone}
	for _, size := range []int64{70, 100} {
		repo.outputs = []jobs.Output{{Role: "primary", Format: "png", ObjectKey: "results/a.png", SizeBytes: size}}
		for _, suffix := range []string{"", "?include=operation"} {
			req := authed(httptest.NewRequest("GET", "/v1/jobs/"+id.String()+suffix, nil))
			w := httptest.NewRecorder()
			s.Routes().ServeHTTP(w, req)
			var result struct {
				Operation    string
				Optimization *optimizationSizes
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
				t.Fatal(w.Body)
			}
			if suffix == "" {
				if result.Operation != "" || result.Optimization != nil {
					t.Fatalf("unexpected legacy fields %s", w.Body)
				}
			} else if result.Operation != "optimize" || result.Optimization == nil || *result.Optimization != (optimizationSizes{100, size, 100 - size, size == 100}) {
				t.Fatal(w.Body)
			}
		}
	}
}

func TestOptimizeFormatOwners(t *testing.T) {
	t.Parallel()
	for _, available := range []string{"image", "document", "both", "none"} {
		t.Run(available, func(t *testing.T) {
			s, _ := newTestServer(&fakeRepo{}, &fakeStorage{}, &fakeQueue{})
			s.SetCapabilityCatalog(&fakeCatalog{allow: func(op, src, dst string) (workerproto.Match, bool) {
				engine := workerproto.DataRoute(op, src, dst)
				return optimizeMatch(engine), op == "optimize" && (available == engine || available == "both")
			}})
			w := httptest.NewRecorder()
			s.Routes().ServeHTTP(w, authed(httptest.NewRequest("GET", "/v1/formats", nil)))
			var response struct {
				Operations map[string]map[string]struct{ Pairs [][2]string }
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil {
				t.Fatal(w.Body)
			}
			got := response.Operations["optimize"]
			for engine, count := range map[string]int{"image": 3, "document": 1} {
				pairs := got[engine].Pairs
				if available != engine && available != "both" {
					count = 0
				}
				if len(pairs) != count {
					t.Fatal(got)
				}
				for _, p := range pairs {
					if p[0] != p[1] || workerproto.DataRoute("optimize", p[0], p[1]) != engine {
						t.Fatal(p)
					}
				}
			}
		})
	}
}
