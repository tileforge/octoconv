package api

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"testing"

	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestPreviewOptIn(t *testing.T) {
	for _, tc := range []struct {
		name, request   string
		reject, enabled bool
	}{
		{"off", "", false, false}, {"disabled", `{"enabled":false}`, false, false},
		{"defaults", `{"enabled":true}`, false, true},
		{"motion on image", `{"enabled":true,"animated":true}`, true, false},
		{"too many", `{"enabled":true,"sizes":[96,128,256,512]}`, true, false},
		{"invalid encoding", `{"enabled":true,"format":"jpeg"}`, true, false},
		{"invalid key", `{"enabled":true,"callback":"test"}`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			srv.SetCapabilityCatalog(&fakeCatalog{found: true, match: workerproto.Match{CapabilityID: "octoconv.convert.image", CapabilityVersion: 1, ClientOperation: "convert", LegacyOperation: "convert", LegacyEngine: "image", ParameterSchema: []byte("{}")}})
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			file, err := form.CreateFormFile("file", "image.png")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = file.Write(pngBytesFixture()); err != nil {
				t.Fatal(err)
			}
			if err := form.WriteField("target", "jpg"); err != nil {
				t.Fatal(err)
			}
			if tc.request != "" {
				if err := form.WriteField("preview", tc.request); err != nil {
					t.Fatal(err)
				}
			}
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
			req := authed(httptest.NewRequest("POST", "/v1/jobs", &body))
			req.Header.Set("Content-Type", form.FormDataContentType())
			rec := httptest.NewRecorder()
			srv.Routes().ServeHTTP(rec, req)
			if tc.reject {
				if rec.Code != 422 {
					t.Fatal(rec.Code, rec.Body.String())
				}
				assertNoUploadOrEnqueue(t, repo, store, q)
				return
			}
			if rec.Code != 202 || repo.created == nil || len(repo.created.Opts) != 0 || (len(repo.created.Preview) > 0) != tc.enabled {
				t.Fatal(rec.Code, rec.Body.String())
			}
			if tc.enabled && !json.Valid(repo.created.Preview) {
				t.Fatal("invalid preview")
			}
		})
	}
}
