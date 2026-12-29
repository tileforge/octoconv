package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/antivirus"
	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/jobs"
)

type testPolicy string

func (m testPolicy) ScanMode(context.Context, uuid.UUID) (string, error) {
	if m == "broken" {
		return "", errors.New("read failed")
	}
	return string(m), nil
}
func (m testPolicy) SetScanMode(context.Context, uuid.UUID, string, string) error {
	return errors.New("not allowed")
}

type testScanner struct {
	verdict string
	scans   int
	last    []byte
}

func (s *testScanner) Scan(_ context.Context, in antivirus.Input) antivirus.Report {
	s.scans++
	s.last, _ = io.ReadAll(io.NewSectionReader(in.File, 0, in.Size))
	return antivirus.Report{ID: uuid.New(), Verdict: s.verdict, Engine: "clamav"}
}

func TestAntivirusGate(t *testing.T) {
	for _, tc := range []struct {
		name, policy, query, verdict string
		status, scans                int
	}{
		{name: "disabled", policy: "disabled", verdict: "detected", status: 202},
		{name: "optional", policy: "optional", status: 202},
		{name: "requested", policy: "optional", query: "?scan=true", verdict: "detected", status: 422, scans: 1},
		{name: "duplicate", policy: "optional", query: "?scan=true&scan=false", status: 422},
		{name: "no downgrade", policy: "required", query: "?scan=false", verdict: "detected", status: 422, scans: 1},
		{name: "encrypted", policy: "required", verdict: "incomplete", status: 422, scans: 1},
		{name: "invalid result", policy: "required", verdict: "unknown", status: 503, scans: 1},
		{name: "failure", policy: "required", verdict: "error", status: 503, scans: 1},
		{name: "db error", policy: "broken", status: 503},
		{name: "invalid policy", policy: "unknown", status: 503},
		{name: "passed", policy: "required", verdict: "no_detection", status: 202, scans: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, storage, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, storage, q)
			srv.SetCapabilityCatalog(imageCatalog())
			scanner := &testScanner{verdict: tc.verdict}
			srv.SetAntivirus(testPolicy(tc.policy), scanner)
			data := pngBytesFixture()
			body, mime := multipartBody(t, "file.png", "jpg", data)
			req := authed(httptest.NewRequest("POST", "/v1/jobs"+tc.query, body))
			req.Header.Set("Content-Type", mime)
			w := httptest.NewRecorder()
			srv.Routes().ServeHTTP(w, req)
			if w.Code != tc.status || scanner.scans != tc.scans {
				t.Fatalf("status %d scans %d: %s", w.Code, scanner.scans, w.Body)
			}
			if tc.scans > 0 && !bytes.Equal(data, scanner.last) {
				t.Fatal("input changed")
			}
			if tc.status != 202 {
				assertNoUploadOrEnqueue(t, repo, storage, q)
			}
		})
	}
}
func TestAntivirusScanAndLibrary(t *testing.T) {
	for _, path := range []string{"/v1/scan", "/v1/inspect", "/v1/library/upload", "/v1/jobs/sync?wait=1"} {
		t.Run(path, func(t *testing.T) {
			store := libraryFake()
			repo := &fakeRepo{}
			srv, _ := newTestServer(repo, store, &fakeQueue{})
			scanner := &testScanner{verdict: antivirus.Detected}
			srv.SetAntivirus(testPolicy(clients.ScanRequired), scanner)
			data := pngBytesFixture()
			body, mime := multipartBody(t, "a.png", "jpg", data)
			if path == "/v1/library/upload" {
				body, mime = bytes.NewBuffer(data), "application/octet-stream"
			}
			req := authed(httptest.NewRequest("POST", path, body))
			req.Header.Set("Content-Type", mime)
			req.Header.Set("X-Octoconv-Filename", "a.png")
			w := httptest.NewRecorder()
			srv.Routes().ServeHTTP(w, req)
			status := 422
			if path == "/v1/scan" {
				status = 200
			}
			if w.Code != status || scanner.scans != 1 || !bytes.Equal(data, scanner.last) {
				t.Fatalf("status %d scans %d: %s", w.Code, scanner.scans, w.Body)
			}
			if repo.created != nil || len(store.dataByKey) != 0 {
				t.Fatal("blocked input retained")
			}
		})
	}
}

func TestAntivirusRepeatKeepsExplicitOptIn(t *testing.T) {
	id := uuid.New()
	repo := &repeatRepoFake{fakeRepo: fakeRepo{getJob: &jobs.Job{ID: id, Status: jobs.StatusDone,
		Operation: "convert", SourceFormat: "png", TargetFormat: "jpg"}},
		inputs: []jobs.Input{{Filename: "source.png", Format: "png", ObjectKey: "uploads/old", SizeBytes: int64(len(pngBytesFixture()))}}}
	store := &repeatStoreFake{available: true}
	srv, resolver := newTestServer(repo, store, &fakeQueue{})
	repo.getJob.ClientID = resolver.client.ID
	srv.SetCapabilityCatalog(imageCatalog())
	scanner := &testScanner{verdict: antivirus.Detected}
	srv.SetAntivirus(testPolicy(clients.ScanOptional), scanner)
	body := bytes.NewBufferString(`{"operation":"convert","target":"webp","opts":{}}`)
	req := authed(httptest.NewRequest("POST", "/v1/jobs/"+id.String()+"/repeat?scan=true", body))
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != 422 || scanner.scans != 1 || store.uploaded || repo.created != nil {
		t.Fatalf("status %d, scans %d, upload %t: %s", w.Code, scanner.scans, store.uploaded, w.Body)
	}
}
