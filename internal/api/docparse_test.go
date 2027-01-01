package api

import (
	"bytes"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestDocParseAdmission(t *testing.T) {
	pdf, err := os.ReadFile("../convert/testdata/ocr/born_digital.pdf")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, target, opts string
		want               int
	}{
		{"markdown", "md", "", 202}, {"json", "json", "{}", 202},
		{"no approval", "md", "", 422}, {"wrong owner", "json", "", 422},
		{"wrong version", "md", "", 422}, {"legacy", "json", "", 422}, {"long budget", "md", "", 422},
		{"options", "md", `{"language":"eng"}`, 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			match := workerproto.Match{CapabilityID: workerproto.DocParseCapability, CapabilityVersion: 1, ClientOperation: "convert", ParameterSchema: []byte(`{"type":"object","additionalProperties":false}`)}
			switch tc.name {
			case "wrong version":
				match.CapabilityVersion++
			case "wrong owner":
				match.CapabilityID = "octoconv.convert.ocr"
			case "legacy":
				match.LegacyEngine = convert.EngineDocument
			case "long budget":
				srv.engineTimeouts[convert.EngineDocument] = time.Hour
			}
			srv.SetCapabilityCatalog(&fakeCatalog{match: match, found: tc.name != "no approval"})
			var b bytes.Buffer
			w := multipart.NewWriter(&b)
			part, err := w.CreateFormFile("file", "unit.pdf")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = part.Write(pdf); err != nil {
				t.Fatal(err)
			}
			for k, v := range map[string]string{"target": tc.target, "opts": tc.opts} {
				if err = w.WriteField(k, v); err != nil {
					t.Fatal(err)
				}
			}
			if err = w.Close(); err != nil {
				t.Fatal(err)
			}
			r := authed(httptest.NewRequest("POST", "/v1/jobs", &b))
			r.Header.Set("Content-Type", w.FormDataContentType())
			rec := httptest.NewRecorder()
			srv.Routes().ServeHTTP(rec, r)
			if rec.Code != tc.want {
				t.Fatalf("got %d %s", rec.Code, rec.Body)
			}
			if tc.want != 202 {
				assertNoUploadOrEnqueue(t, repo, store, q)
				return
			}
			j := repo.created
			if j == nil || j.CapabilityID != workerproto.DocParseCapability || j.Engine != convert.EngineDocument ||
				j.CapabilityVersion != 1 || j.DispatchOwner != "protocol" || q.enqueueCalls != 0 {
				t.Fatalf("wrong dispatch %+v", j)
			}
		})
	}
}
