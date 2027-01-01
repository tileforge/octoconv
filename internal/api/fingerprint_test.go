package api

import (
	"net/http/httptest"
	"testing"

	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestFingerprintAdmission(t *testing.T) {
	step := readCADFixture(t, "public/2020_corner_bracket-Corner.step")
	for _, tc := range []struct {
		name, target, opts string
		status             int
	}{
		{"library", "json", "", 202}, {"public", "json", "", 422},
		{"wrong target", "png", "", 422}, {"wrong owner", "json", "", 422},
		{"missing profile", "json", "", 422}, {"options", "json", `{"flag":"test"}`, 422},
		{"quota", "json", "", 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			m := workerproto.Match{CapabilityID: workerproto.FingerprintCapability, CapabilityVersion: 1,
				ClientOperation: "fingerprint", LegacyOperation: "fingerprint", LegacyEngine: "cad", ParameterSchema: []byte("{}")}
			if tc.name == "wrong owner" {
				m.CapabilityID = "octoconv.render.cad"
			}
			if tc.name == "quota" {
				repo.preAdmitErr = jobs.ErrDailyBytesLimit
			}
			srv.SetCapabilityCatalog(&fakeCatalog{match: m, found: tc.name != "missing profile"})
			buf, ct := multipartFields(t, "model.STP", step, map[string]string{"operation": "fingerprint", "target": tc.target, "opts": tc.opts})
			req := authed(httptest.NewRequest("POST", "/v1/jobs", buf))
			req.Header.Set("Content-Type", ct)
			if tc.name != "public" {
				req = req.WithContext(withFingerprintAdmission(req.Context()))
			}
			w := httptest.NewRecorder()
			srv.Routes().ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("got %d: %s", w.Code, w.Body)
			}
			if tc.status != 202 {
				assertNoUploadOrEnqueue(t, repo, store, q)
				return
			}
			j := repo.created
			if j == nil || j.DispatchOwner != "protocol" || j.CapabilityID != m.CapabilityID || j.Engine != "cad" ||
				j.Operation != "fingerprint" || j.TargetFormat != "json" || len(j.Inputs) != 1 || j.Inputs[0].Format != "step" ||
				repo.preAdmitCalls != 1 || repo.preAdmitBytes != int64(len(step)) || q.enqueueCalls != 0 {
				t.Fatalf("unexpected admission %+v", j)
			}
		})
	}
}
