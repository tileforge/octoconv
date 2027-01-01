package api

import (
	"bytes"
	"mime/multipart"
	"net/http/httptest"
	"testing"

	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestPDFJobAdmission(t *testing.T) {
	const pdf = "%PDF-1.7\n"
	for _, tc := range []struct {
		name, opts, target string
		inputs             []string
		status             int
	}{
		{name: "merge", opts: `{"action":"merge"}`, inputs: []string{pdf, pdf + "a"}, status: 202},
		{name: "rotate", opts: `{"action":"rotate","angle":90}`, inputs: []string{pdf}, status: 202},
		{name: "split", opts: `{"action":"split"}`, target: "zip", inputs: []string{pdf}, status: 202},
		{name: "no worker", opts: `{"action":"merge"}`, inputs: []string{pdf, pdf}, status: 422},
		{name: "last part", opts: `{"action":"merge"}`, inputs: []string{pdf, pdf, "bad"}, status: 422},
		{name: "missing input", opts: `{"action":"merge"}`, inputs: []string{pdf}, status: 422},
		{name: "no options", inputs: []string{pdf}, status: 422},
		{name: "extra input", opts: `{"action":"rotate","angle":90}`, inputs: []string{pdf, pdf}, status: 422},
		{name: "repeated action", opts: `{"action":"merge","action":"merge"}`, inputs: []string{pdf, pdf}, status: 422},
		{name: "disallowed engine", opts: `{"action":"merge"}`, inputs: []string{pdf, pdf}, status: 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			match := workerproto.Match{CapabilityID: workerproto.PDFCapability, CapabilityVersion: 1,
				ClientOperation: "pdf", LegacyOperation: "pdf", LegacyEngine: "document", ParameterSchema: []byte("{}")}
			if tc.name == "disallowed engine" {
				match.LegacyEngine = "image"
			}
			srv.SetCapabilityCatalog(&fakeCatalog{match: match, found: tc.name != "no worker"})
			var b bytes.Buffer
			form := multipart.NewWriter(&b)
			for _, data := range tc.inputs {
				f, err := form.CreateFormFile("file", "invoice.pdf")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = f.Write([]byte(data)); err != nil {
					t.Fatal(err)
				}
			}
			target := tc.target
			if target == "" {
				target = "pdf"
			}
			for key, value := range map[string]string{"operation": "pdf", "opts": tc.opts, "target": target} {
				if err := form.WriteField(key, value); err != nil {
					t.Fatal(err)
				}
			}
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
			r := authed(httptest.NewRequest("POST", "/v1/jobs", &b))
			r.Header.Set("Content-Type", form.FormDataContentType())
			w := httptest.NewRecorder()
			srv.Routes().ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if tc.status != 202 {
				assertNoUploadOrEnqueue(t, repo, store, q)
				return
			}
			job := repo.created
			if job == nil || job.DispatchOwner != "protocol" || len(job.Inputs) != len(tc.inputs) {
				t.Fatalf("bad job: %+v", job)
			}
			for i, input := range job.Inputs {
				if input.Ordinal != i || input.Format != "pdf" || input.SizeBytes != int64(len(tc.inputs[i])) {
					t.Fatalf("bad order or type %+v", input)
				}
				if i > 0 && input.ObjectKey == job.Inputs[0].ObjectKey {
					t.Fatal("same-name inputs collided")
				}
			}
		})
	}
}

func TestPDFEstimateSizeLimit(t *testing.T) {
	srv, client := newTestServer(&fakeRepo{}, &fakeStorage{}, &fakeQueue{})
	match := workerproto.Match{CapabilityID: workerproto.PDFCapability, CapabilityVersion: 1,
		ClientOperation: "pdf", LegacyOperation: "pdf", LegacyEngine: "document", ParameterSchema: []byte("{}")}
	srv.SetCapabilityCatalog(&fakeCatalog{match: match, found: true})
	for _, tc := range []struct {
		name             string
		configured, want int64
	}{
		{name: "document ceiling", configured: 50 << 20, want: 50 << 20},
		{name: "worker ceiling", configured: 150 << 20, want: 100 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv.maxEngineBytes = map[string]int64{"document": tc.configured}
			for _, size := range []int64{tc.want, tc.want + 1} {
				count := 0
				for _, offer := range srv.availableOperations(t.Context(), client.client.ID, "pdf", size) {
					if offer.Operation != "pdf" {
						continue
					}
					count++
					if offer.MaxBytes != tc.want || offer.Available != (size <= tc.want) {
						t.Fatalf("size %d: offer %+v", size, offer)
					}
				}
				if count != 2 {
					t.Fatalf("expected two PDF offers, got %d", count)
				}
			}
		})
	}
}
