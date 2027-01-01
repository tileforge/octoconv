package api

import (
	"bytes"
	"github.com/tileforge/octoconv/internal/workerproto"
	"mime/multipart"
	"net/http/httptest"
	"testing"
)

func TestTemplateAdmission(t *testing.T) {
	type part struct {
		name string
		data []byte
	}
	data := part{name: "order.json", data: []byte(`{"id":"A"}`)}
	picture := part{name: "preview.png", data: pngBytesFixture()}
	doc := part{name: "template.docx", data: docxFixture(t)}
	for _, tc := range []struct {
		name, target, opts string
		parts              []part
		status             int
	}{
		{name: "filled DOCX", target: "docx", parts: []part{doc, data}, status: 202},
		{name: "PDF and picture", target: "pdf", parts: []part{doc, data, picture}, status: 202},
		{name: "wrong order", target: "pdf", parts: []part{doc, picture, data}, status: 422},
		{name: "missing data", target: "pdf", parts: []part{doc}, status: 422},
		{name: "duplicate names", target: "pdf", parts: []part{doc, data, picture, picture}, status: 422},
		{name: "second JSON", target: "pdf", parts: []part{doc, data, {name: "again.json", data: data.data}}, status: 422},
		{name: "invalid image", target: "pdf", parts: []part{doc, data, {name: "image.jpg", data: picture.data}}, status: 422},
		{name: "duplicate keys", target: "pdf", parts: []part{doc, {name: "data.json", data: []byte(`{"x":1,"x":2}`)}}, status: 422},
		{name: "wrong data type", target: "pdf", parts: []part{doc, {name: "data.json", data: []byte("[]")}}, status: 422},
		{name: "invalid options", target: "pdf", opts: `{"data":"hidden"}`, parts: []part{doc, data}, status: 422},
		{name: "no worker", target: "docx", parts: []part{doc, data}, status: 422},
		{name: "ordinary role", target: "pdf", parts: []part{doc, data}, status: 422},
		{name: "wrong output", target: "png", parts: []part{doc, data}, status: 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			m := workerproto.Match{CapabilityID: workerproto.TemplateCapability, CapabilityVersion: 1,
				ClientOperation: "template", LegacyOperation: "template", LegacyEngine: "document", ParameterSchema: []byte("{}")}
			if tc.name == "ordinary role" {
				m.CapabilityID = "octoconv.convert.document"
			}
			srv.SetCapabilityCatalog(&fakeCatalog{match: m, found: tc.name != "no worker"})
			var buf bytes.Buffer
			form := multipart.NewWriter(&buf)
			for _, item := range tc.parts {
				file, err := form.CreateFormFile("file", item.name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = file.Write(item.data); err != nil {
					t.Fatal(err)
				}
			}
			for k, v := range map[string]string{"operation": "template", "target": tc.target, "opts": tc.opts} {
				if err := form.WriteField(k, v); err != nil {
					t.Fatal(err)
				}
			}
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
			req := authed(httptest.NewRequest("POST", "/v1/jobs", &buf))
			req.Header.Set("Content-Type", form.FormDataContentType())
			w := httptest.NewRecorder()
			srv.Routes().ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("got %d: %s", w.Code, w.Body)
			}
			if tc.status != 202 {
				assertNoUploadOrEnqueue(t, repo, store, q)
				return
			}
			job := repo.created
			if job == nil || job.CapabilityID != m.CapabilityID || job.DispatchOwner != "protocol" || len(job.Inputs) != len(tc.parts) {
				t.Fatalf("job %+v", job)
			}
			for i, input := range job.Inputs {
				if input.Filename != tc.parts[i].name || input.Ordinal != i || input.Format != []string{"docx", "json", "png"}[i] {
					t.Fatalf("bad input %+v", input)
				}
			}
		})
	}
}
