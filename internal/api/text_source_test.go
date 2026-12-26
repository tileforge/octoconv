package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
)

func TestTextSource(t *testing.T) {
	id := uuid.New()
	data := []byte("# Заголовок\n<script>alert(1)</script>")
	in := jobs.Input{Filename: "notice.md", Format: "md", SizeBytes: int64(len(data)), ObjectKey: storage.InputKey(id, 0, "notice.md")}
	job := &jobs.Job{ID: id, SourceFormat: "md", Status: jobs.StatusDone}
	repo := &repeatRepoFake{fakeRepo: fakeRepo{getJob: job}, inputs: []jobs.Input{in}}
	store := &repeatStoreFake{available: true, dataByKey: map[string][]byte{in.ObjectKey: data}}
	srv, resolver := newTestServer(repo, store, &fakeQueue{})
	job.ClientID = resolver.client.ID
	router := srv.Routes()
	get := func(path string, viewer bool, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := authed(httptest.NewRequest(http.MethodGet, path, nil))
		if viewer {
			r = r.WithContext(context.WithValue(r.Context(), workspaceKey{}, accounts.Session{User: accounts.User{Role: accounts.Viewer}}))
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		if rec.Code != status {
			t.Fatalf("status %d, want %d", rec.Code, status)
		}
		return rec
	}
	const header = "X-Octoconv-Text-Source"
	if get("/v1/formats", false, 200).Header().Get(header) != "v1" || get("/v1/formats", true, 200).Header().Get(header) != "" {
		t.Fatal("unexpected text capability")
	}
	path := "/v1/jobs/" + id.String()
	get(path+"/media-source", false, 404)
	path += "/source"
	get(path, true, 404)
	job.ClientID = uuid.New()
	get(path, false, 404)
	job.ClientID = resolver.client.ID
	repo.inputs[0].ObjectKey = storage.InputKey(uuid.New(), 0, in.Filename)
	get(path, false, 404)
	repo.inputs[0] = in
	repo.inputs[0].Format = "html"
	get(path, false, 404)
	repo.inputs[0] = in
	repo.inputs[0].SizeBytes = maxTextSourceBytes + 1
	get(path, false, 413)
	if store.reads != 0 {
		t.Fatal("read unavailable or oversized text")
	}
	repo.inputs[0] = in
	out := get(path, false, 200)
	if !bytes.Equal(data, out.Body.Bytes()) || out.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(out.Header().Get("Content-Disposition"), "attachment") || !strings.Contains(out.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatal("expected an opaque attachment")
	}
}
