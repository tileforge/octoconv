package api

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/workerproto"
)

type testPreviews struct{ *fakeCatalog }

func (c testPreviews) PreviewFormats(context.Context) (map[string][]convert.Pair, error) {
	if !c.found {
		return nil, c.err
	}
	return map[string][]convert.Pair{"image": {{From: "png", To: "png"}}, "ocr": {{From: "png", To: "png"}}}, nil
}

func TestProtocolPreview(t *testing.T) {
	for _, tc := range []struct {
		name, opts string
		want       int
	}{
		{"approved", "", 202}, {"empty", " { } ", 202}, {"disabled", "", 422}, {"over budget", "", 422},
		{"wrong version", "", 422}, {"wrong id", "", 422}, {"conversion", "", 422},
		{"conversion options", `{"quality":75}`, 422}, {"not an object", "null", 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			m := workerproto.Match{CapabilityID: "octoconv.render.image", CapabilityVersion: 1, ClientOperation: "render", LegacyOperation: "render", LegacyEngine: "image", ParameterSchema: []byte("{}")}
			switch tc.name {
			case "wrong version":
				m.CapabilityVersion++
			case "wrong id":
				m.CapabilityID = "octoconv.convert.image"
			case "conversion":
				m.LegacyOperation = "convert"
			case "over budget":
				srv.engineTimeouts["image"] = time.Hour
			}
			srv.SetCapabilityCatalog(testPreviews{&fakeCatalog{match: m, found: tc.name != "disabled"}})
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			file, err := form.CreateFormFile("file", "image.png")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = file.Write(pngBytesFixture()); err != nil {
				t.Fatal(err)
			}
			for k, v := range map[string]string{"operation": "render", "target": "png", "opts": tc.opts} {
				if err := form.WriteField(k, v); err != nil {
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
			if tc.want != 202 {
				code := errcode.UnsupportedConversion
				if tc.opts != "" {
					code = errcode.InvalidOptions
				}
				assertClientError(t, rec, tc.want, code)
				assertNoUploadOrEnqueue(t, repo, store, q)
			} else if j := repo.created; rec.Code != 202 || j == nil || j.Operation != "render" || j.Engine != "image" || j.CapabilityID != m.CapabilityID || j.CapabilityVersion != 1 || j.DispatchOwner != "protocol" || q.enqueueCalls != 0 {
				t.Fatalf("unexpected dispatch %+v: %d %s", j, rec.Code, rec.Body.String())
			}
		})
	}
}
