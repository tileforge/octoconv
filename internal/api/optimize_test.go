package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func optimizeMatch(engine string) workerproto.Match {
	id := workerproto.OptimizeImageCapability
	if engine == "document" {
		id = workerproto.OptimizeDocumentCapability
	} else if engine == "av" {
		id = workerproto.OptimizeAVCapability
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
		{"mp4", "mp4", "mp4", "av", "", mp4BytesFixture(), 202},
		{"mov", "mov", "mov", "av", `{"mode":"lossy"}`, []byte("\x00\x00\x00\x14ftypqt  "), 202},
		{"mkv", "mkv", "mkv", "av", `{"mode":"lossy","level":"strong"}`, mkvBytesFixture(), 202},
		{"webm", "webm", "webm", "av", `{"mode":"lossy","level":"light"}`, webmBytesFixture(), 202},
		{"mp3", "mp3", "mp3", "av", `{"mode":"lossless"}`, []byte{0xff, 0xfb, 0x90, 0}, 202},
		{"m4a", "m4a", "m4a", "av", `{"mode":"lossy","level":"balanced"}`, []byte("\x00\x00\x00\x1cftypM4A "), 202},
		{"ogg", "ogg", "ogg", "av", "", []byte("OggS"), 202},
		{"mp4 as m4a", "m4a", "m4a", "av", "", mp4BytesFixture(), 422},
		{"speech worker", "mp3", "mp3", "audio", "", []byte{0xff, 0xfb, 0x90, 0}, 422},
		{"level without mode", "mp4", "mp4", "av", `{"level":"strong"}`, mp4BytesFixture(), 422},
		{"photo quality", "mp4", "mp4", "av", `{"mode":"lossy","quality":82}`, mp4BytesFixture(), 422},
		{"mp4 wrong owner", "mp4", "mp4", "image", "", mp4BytesFixture(), 422},
		{"mp4 unavailable", "mp4", "mp4", "av", "", mp4BytesFixture(), 422},
		{"mp4 wrong version", "mp4", "mp4", "av", "", mp4BytesFixture(), 422},
		{"mp4 wrong signature", "mp4", "mp4", "av", "", pdfBytesFixture(), 422},
		{"mp4 format change", "mp4", "mov", "av", "", mp4BytesFixture(), 422},
		{"mp4 engine limit", "mp4", "mp4", "av", "", paddedMP4Fixture(101), 413},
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
			switch tc.name {
			case "mp4 wrong version":
				m.CapabilityVersion++
			case "mp4 engine limit":
				s.maxEngineBytes["av"] = 100
			}
			s.SetCapabilityCatalog(&fakeCatalog{match: m, found: tc.name != "unavailable" && tc.name != "mp4 unavailable"})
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
			if tc.engine == "av" {
				if store.contentType != convert.MIMEType(tc.target) || q.enqueueCalls != 0 {
					t.Fatal("bad media dispatch")
				}
				opts := repo.created.Opts
				if !strings.Contains(tc.opts, "lossy") {
					if len(opts) != 1 || opts["mode"] != "lossless" {
						t.Fatalf("expected lossless defaults, got %v", opts)
					}
				} else if opts["mode"] != "lossy" || opts["level"] == nil || tc.name == "mov" && opts["level"] != "balanced" {
					t.Fatalf("bad lossy settings %v", opts)
				}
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
	for _, available := range []string{"image", "document", "av", "all", "none"} {
		t.Run(available, func(t *testing.T) {
			s, _ := newTestServer(&fakeRepo{}, &fakeStorage{}, &fakeQueue{})
			s.SetCapabilityCatalog(&fakeCatalog{allow: func(op, src, dst string) (workerproto.Match, bool) {
				engine := workerproto.DataRoute(op, src, dst)
				return optimizeMatch(engine), op == "optimize" && (available == engine || available == "all")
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
			for engine, count := range map[string]int{"image": 3, "document": 1, "av": 7} {
				pairs := got[engine].Pairs
				if available != engine && available != "all" {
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

func TestOptimizeRejectsAttachments(t *testing.T) {
	t.Parallel()
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	s, _ := newTestServer(repo, store, q)
	s.SetCapabilityCatalog(&fakeCatalog{match: optimizeMatch("av"), found: true})
	body, ct := multipartParts(t, "mp4", [2]string{"first.mp4", string(mp4BytesFixture())}, [2]string{"extra.mp4", string(mp4BytesFixture())})
	req := authed(httptest.NewRequest("POST", "/v1/jobs?operation=optimize", body))
	req.Header.Set("Content-Type", ct)
	w := httptest.NewRecorder()
	s.Routes().ServeHTTP(w, req)
	if w.Code != 422 {
		t.Fatalf("got %d: %s", w.Code, w.Body)
	}
	assertNoUploadOrEnqueue(t, repo, store, q)
}

func TestOptimizeRepeatLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, format, engine string
		size                 int64
		status               int
	}{
		{"above photo limit", "mp4", "av", 101 << 20, 409},
		{"above host limit", "mp4", "av", 301 << 20, 413},
		{"existing photo limit", "jpg", "image", 101 << 20, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.New()
			repo := &repeatRepoFake{inputs: []jobs.Input{{Format: tc.format, Filename: "example." + tc.format, SizeBytes: tc.size}}}
			// An expired object proves the preflight passed without a large fixture.
			store := &repeatStoreFake{}
			srv, resolver := newTestServer(repo, store, &fakeQueue{})
			srv.maxUploadByte = 300 << 20
			srv.SetCapabilityCatalog(&fakeCatalog{match: optimizeMatch(tc.engine), found: true})
			repo.getJob = &jobs.Job{ID: id, ClientID: resolver.client.ID, Status: jobs.StatusDone, SourceFormat: tc.format}
			w := httptest.NewRecorder()
			srv.Routes().ServeHTTP(w, authed(httptest.NewRequest("POST", "/v1/jobs/"+id.String()+"/repeat", strings.NewReader(`{"operation":"optimize","target":"`+tc.format+`"}`))))
			if w.Code != tc.status || repo.created != nil || store.reads != 0 {
				t.Fatalf("got %d: %s", w.Code, w.Body)
			}
		})
	}
}
