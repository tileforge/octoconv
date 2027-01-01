package api

import (
	"net/http/httptest"
	"testing"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestCutoutAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target, opts string
		status             int
	}{
		{"same format", "png", "", 202},
		{"lossless", "webp", `{"background":"#E6cc17"}`, 202},
		{"other engine", "png", "", 422},
		{"inactive", "png", "", 422},
		{"invalid color", "png", `{"background":"blue"}`, 422},
		{"unsupported option", "webp", `{"quality":10}`, 422},
		{"unsupported format", "jpg", "", 422},
		{"at limit", "png", "", 202},
		{"too large", "png", "", 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			match := workerproto.Match{CapabilityID: workerproto.CutoutCapability, CapabilityVersion: 1, ClientOperation: "cutout", LegacyOperation: "cutout", LegacyEngine: convert.EngineImage, ParameterSchema: []byte("{}")}
			if tc.name == "other engine" {
				match.CapabilityID = "octoconv.convert.image"
			}
			srv.SetCapabilityCatalog(&fakeCatalog{match: match, found: tc.name != "inactive"})
			data := pngBytesFixture()
			// Keep the whole multipart request below the server ceiling so
			// these cases exercise the operation's per-file limit.
			srv.maxUploadByte = workerproto.MaxCutoutBytes + (1 << 20)
			switch tc.name {
			case "at limit":
				data = paddedPNGFixture(workerproto.MaxCutoutBytes)
			case "too large":
				data = paddedPNGFixture(workerproto.MaxCutoutBytes + 1)
			}
			body, ct := multipartFields(t, "product.png", data, map[string]string{"operation": "cutout", "target": tc.target, "opts": tc.opts})
			req := authed(httptest.NewRequest("POST", "/v1/jobs", body))
			req.Header.Set("Content-Type", ct)
			w := httptest.NewRecorder()
			srv.Routes().ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("got %d: %s", w.Code, w.Body)
			}
			if w.Code != 202 {
				assertNoUploadOrEnqueue(t, repo, store, q)
				return
			}
			if j := repo.created; j == nil || j.Operation != "cutout" || j.Engine != "image" || j.CapabilityID != workerproto.CutoutCapability || j.DispatchOwner != "protocol" {
				t.Fatalf("wrong assignment: %+v", j)
			}
		})
	}
}
