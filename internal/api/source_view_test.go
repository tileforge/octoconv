package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
)

func TestViewSource(t *testing.T) {
	id := uuid.New()
	data := pngBytesFixture()
	job := &jobs.Job{ID: id, Status: jobs.StatusDone, Operation: "convert", SourceFormat: "png", TargetFormat: "jpg"}
	in := jobs.Input{ObjectKey: "private/original", Filename: "source.png", SizeBytes: int64(len(data)), Format: "png"}
	repo := &repeatRepoFake{fakeRepo: fakeRepo{getJob: job}, inputs: []jobs.Input{in}}
	store := &repeatStoreFake{available: true, dataByKey: map[string][]byte{in.ObjectKey: data}}
	srv, resolver := newTestServer(repo, store, &fakeQueue{})
	job.ClientID = resolver.client.ID
	router := srv.Routes()
	path := "/v1/jobs/" + id.String() + "/source"
	read := func(path string, role string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := authed(httptest.NewRequest(http.MethodGet, path, nil))
		if role != "" {
			req = req.WithContext(context.WithValue(req.Context(), workspaceKey{}, accounts.Session{User: accounts.User{Role: role}}))
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s: got %d want %d", path, rec.Code, want)
		}
		return rec
	}
	if read("/v1/formats", "", 200).Header().Get("X-Octoconv-Source-View") != "v1" || read("/v1/formats", accounts.Viewer, 200).Header().Get("X-Octoconv-Source-View") != "" {
		t.Fatal("incorrect role discovery")
	}
	read(path, accounts.Viewer, 404)
	read("/v1/jobs/not-an-id/source", "", 400)
	job.ClientID = uuid.New()
	foreign := read(path, "", 404)
	repo.getErr = jobs.ErrNotFound
	if read(path, "", 404).Body.String() != foreign.Body.String() {
		t.Fatal("ownership leak")
	}
	repo.getErr = nil
	job.ClientID = resolver.client.ID
	job.SourceFormat = "svg"
	read(path, "", 404)
	job.SourceFormat = "png"
	repo.inputs[0].Ordinal = 1
	read(path, "", 404)
	repo.inputs[0] = in
	repo.inputs[0].SizeBytes = maxViewSourceBytes + 1
	read(path, "", 413)
	if store.reads != 0 {
		t.Fatal("storage read before authorization or above limit")
	}
	repo.inputs[0] = in
	rec := read(path, "", 200)
	if !bytes.Equal(rec.Body.Bytes(), data) || rec.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.Contains(rec.Header().Get("Cache-Control"), "no-store") || rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatal("unexpected source response")
	}
	if store.reads != 1 {
		t.Fatal("unexpected duplicate storage read")
	}
	repo.inputs = nil
	read(path, "", 404)
	repo.inputs = []jobs.Input{in}
	store.expireOnRead = true
	read(path, "", 404)
	store.probeErr = errors.New("storage unavailable")
	read(path, "", 503)
}

func TestViewSourceRepairSTL(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	data := meshSTL([][3]int{{0, 1, 2}})
	job := &jobs.Job{ID: id, Status: jobs.StatusDone, Operation: "repair", Engine: "cad", SourceFormat: "stl", TargetFormat: "stl"}
	in := jobs.Input{Filename: "part.stl", Format: "stl", ObjectKey: storage.InputKey(id, 0, "part.stl"), SizeBytes: int64(len(data))}
	repo := &repeatRepoFake{fakeRepo: fakeRepo{getJob: job}, inputs: []jobs.Input{in}}
	store := &repeatStoreFake{available: true, dataByKey: map[string][]byte{in.ObjectKey: data}}
	srv, resolver := newTestServer(repo, store, &fakeQueue{})
	job.ClientID = resolver.client.ID
	router := srv.Routes()
	check := func(status int) {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, authed(httptest.NewRequest("GET", "/v1/jobs/"+id.String()+"/source", nil)))
		if w.Code != status || status == 200 && !bytes.Equal(data, w.Body.Bytes()) {
			t.Fatalf("unexpected source response %d", w.Code)
		}
	}
	check(200)
	repo.inputs[0].ObjectKey = "unrelated"
	check(404)
	repo.inputs[0] = in
	repo.inputs[0].SizeBytes = maxViewSourceBytes + 1
	check(413)
	repo.inputs[0] = in
	job.Operation = "convert"
	check(404)
	job.Operation = "repair"
	job.ClientID = uuid.New()
	check(404)
	if store.reads != 1 {
		t.Fatal("unexpected storage reads")
	}
}
