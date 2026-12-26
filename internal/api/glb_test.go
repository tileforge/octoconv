package api

import (
	"bytes"
	"net/http/httptest"
	"testing"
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
