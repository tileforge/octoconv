package api

import (
	"bytes"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestGLBOnlyWithMatchingManifest(t *testing.T) {
	srv, _ := newTestServer(&fakeRepo{}, &fakeStorage{}, &fakeQueue{})
	for _, version := range []int{0, 1, 2, 3} {
		if version != 0 {
			match := cadMatch("octoconv.convert.cad", "convert")
			match.CapabilityVersion = version
			srv.SetCapabilityCatalog(&fakeCatalog{found: true, match: match})
		}
		w := httptest.NewRecorder()
		srv.Routes().ServeHTTP(w, authed(httptest.NewRequest("GET", "/v1/formats", nil)))
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		for _, src := range []string{"step", "iges", "stl"} {
			_, _, enabled, err := srv.resolveJobPair(t.Context(), "convert", src, "glb")
			expected := 0
			if version == 2 {
				expected = 2
			}
			if err != nil || enabled != (version == 2) || bytes.Count(w.Body.Bytes(), []byte(`["`+src+`","glb"]`)) != expected {
				t.Errorf("version %d source %s, incorrect discovery or admission", version, src)
			}
		}
	}
}

func TestGLBDiscoveryRespectsFileLinkBudget(t *testing.T) {
	srv := newCADCeilingServer(&fakeRepo{}, &fakeStorage{}, &fakeQueue{})
	match := cadMatch("octoconv.convert.cad", "convert")
	match.CapabilityVersion = 2
	srv.SetCapabilityCatalog(&fakeCatalog{found: true, match: match})
	for _, seconds := range []int{workerproto.FileLinkMaxTTLSeconds, workerproto.FileLinkMaxTTLSeconds + 1} {
		srv.engineTimeouts = map[string]time.Duration{"cad": time.Duration(seconds) * time.Second}
		_, _, admitted, err := srv.resolveJobPair(t.Context(), "convert", "step", "glb")
		w := httptest.NewRecorder()
		srv.Routes().ServeHTTP(w, authed(httptest.NewRequest("GET", "/v1/formats", nil)))
		advertised := bytes.Contains(w.Body.Bytes(), []byte(`["step","glb"]`))
		rep := postCADInspect(t, srv, "sample.step", readCADFixture(t, "public/LM8UU.step"))
		offered := false
		for _, o := range rep.Operations {
			if o.Target == "glb" {
				offered = true
			}
		}
		want := seconds <= workerproto.FileLinkMaxTTLSeconds
		if err != nil || w.Code != 200 || advertised != want || offered != want || admitted != want {
			t.Fatalf("budget %ds: admitted %t, advertised %t, offered %t, err %v", seconds, admitted, advertised, offered, err)
		}
	}
}
