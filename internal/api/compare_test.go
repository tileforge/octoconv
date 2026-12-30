package api

import (
	"bytes"
	"github.com/tileforge/octoconv/internal/workerproto"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"testing"
)

func TestCompareAdmission(t *testing.T) {
	type part struct {
		name string
		data []byte
	}
	plate := part{name: "plate.STP", data: readCADFixture(t, "public/2020_corner_bracket-Corner.step")}
	pdfBytes, err := os.ReadFile("../convert/testdata/ocr/born_digital.pdf")
	if err != nil {
		t.Fatal(err)
	}
	pdf := part{name: "sheet.pdf", data: pdfBytes}
	dxf := part{name: "drawing.dxf", data: readCADFixture(t, "dxf/wide.dxf")}
	other := part{name: "b.step", data: plate.data}
	for _, tc := range []struct {
		name, target, opts string
		parts              []part
		status             int
	}{
		{name: "pdf", target: "png", parts: []part{pdf, pdf}, opts: `{"page":1,"revision_page":2,"align":true}`, status: 202},
		{name: "dxf", target: "png", parts: []part{dxf, dxf}, opts: `{"align":true}`, status: 202},
		{name: "bad page", target: "png", parts: []part{pdf, pdf}, opts: `{"revision_page":0}`, status: 422},
		{name: "dxf page", target: "png", parts: []part{dxf, dxf}, opts: `{"page":2}`, status: 422},
		{name: "mixed", target: "png", parts: []part{dxf, pdf}, status: 422},
		{name: "fake pdf", target: "png", parts: []part{pdf, {"rev.pdf", dxf.data}}, status: 422},
		{name: "wrong stack", target: "png", parts: []part{pdf, pdf}, status: 422},
		{name: "original", target: "glb", parts: []part{plate, other}, status: 202},
		{name: "same names", target: "glb", opts: `{"align":true}`, parts: []part{plate, plate}, status: 202},
		{name: "missing", target: "glb", parts: []part{plate}, status: 422},
		{name: "extra", target: "glb", parts: []part{plate, other, plate}, status: 422},
		{name: "truncated", target: "glb", parts: []part{plate, {name: "bad.step", data: []byte("ISO-10303-21;")}}, status: 422},
		{name: "wrong type", target: "glb", parts: []part{plate, {name: "other.pdf", data: plate.data}}, status: 422},
		{name: "options", target: "glb", opts: `{"align":"true"}`, parts: []part{plate, other}, status: 422},
		{name: "no worker", target: "glb", parts: []part{plate, other}, status: 422},
		{name: "ordinary role", target: "glb", parts: []part{plate, other}, status: 422},
		{name: "wrong output", target: "png", parts: []part{plate, other}, status: 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			m := workerproto.Match{CapabilityID: workerproto.CompareCapability, CapabilityVersion: 1,
				ClientOperation: "compare", LegacyOperation: "compare", LegacyEngine: "cad", ParameterSchema: []byte("{}")}
			expected := "step"
			if tc.parts[0].name == pdf.name || tc.parts[0].name == dxf.name {
				if tc.name != "wrong stack" {
					m.CapabilityID = workerproto.DrawingCompareCapability
				}
				expected = "pdf"
				if tc.parts[0].name == dxf.name {
					expected = "dxf"
				}
			}
			if tc.name == "ordinary role" {
				m.CapabilityID = "octoconv.convert.cad"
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
			for k, v := range map[string]string{"operation": "compare", "target": tc.target, "opts": tc.opts} {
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
				if input.Filename != tc.parts[i].name || input.Ordinal != i || input.Format != expected {
					t.Fatalf("bad input %+v", input)
				}
			}
		})
	}
}
