package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
)

type mediaStoreFake struct {
	repeatStoreFake
	calls            int
	key, contentType string
	ttl              time.Duration
	signErr          error
}

func (s *mediaStoreFake) PresignMediaRead(_ context.Context, key, mime string, ttl time.Duration) (string, error) {
	s.calls++
	s.key, s.contentType, s.ttl = key, mime, ttl
	return "https://files.example/signed", s.signErr
}

func TestMediaSource(t *testing.T) {
	id := uuid.New()
	in := jobs.Input{Filename: "Запись 01.mp4", Format: "mp4", SizeBytes: 200 << 20}
	in.ObjectKey = storage.InputKey(id, 0, in.Filename)
	job := &jobs.Job{ID: id, SourceFormat: "mp4", TargetFormat: "webm", Status: jobs.StatusDone}
	repo := &repeatRepoFake{fakeRepo: fakeRepo{getJob: job}, inputs: []jobs.Input{in}}
	store := &mediaStoreFake{}
	store.available = true
	srv, resolver := newTestServer(repo, store, &fakeQueue{})
	job.ClientID = resolver.client.ID
	srv.presignTTL = 3 * time.Minute
	router := srv.Routes()
	path := "/v1/jobs/" + id.String() + "/media-source"
	read := func(endpoint, role string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := authed(httptest.NewRequest(http.MethodGet, endpoint, nil))
		if role != "" {
			req = req.WithContext(context.WithValue(req.Context(), workspaceKey{}, accounts.Session{User: accounts.User{Role: role}}))
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s: got %d, want %d", endpoint, rec.Code, want)
		}
		return rec
	}
	if read("/v1/formats", "", 200).Header().Get("X-Octoconv-Media-Source") != "v1" || read("/v1/formats", accounts.Viewer, 200).Header().Get("X-Octoconv-Media-Source") != "" {
		t.Fatal("incorrect feature discovery")
	}
	read("/v1/jobs/invalid/media-source", "", 400)
	read(path, accounts.Viewer, 404)
	job.ClientID = uuid.New()
	foreign := read(path, "", 404)
	repo.getErr = jobs.ErrNotFound
	if read(path, "", 404).Body.String() != foreign.Body.String() {
		t.Fatal("ownership leaked")
	}
	repo.getErr = nil
	job.ClientID = resolver.client.ID
	read("/v1/jobs/"+id.String()+"/source", "", 404)
	job.SourceFormat = "pdf"
	read(path, "", 404)
	job.SourceFormat = "mp4"
	repo.inputs[0].ObjectKey = storage.InputKey(uuid.New(), 0, in.Filename)
	read(path, "", 404)
	repo.inputs[0] = in
	repo.inputs[0].Format = "mp3"
	read(path, "", 404)
	repo.inputs[0] = in
	repo.inputs[0].Ordinal = 1
	read(path, "", 404)
	if store.calls != 0 || store.probes != 0 {
		t.Fatal("invalid request reached storage")
	}
	repo.inputs[0] = in
	store.available = false
	read(path, "", 404)
	store.probeErr = errors.New("unavailable")
	read(path, "", 503)
	if store.calls != 0 {
		t.Fatal("signed unavailable object")
	}
	store.available = true
	store.probeErr = nil
	response := read(path, "", 200)
	var body struct {
		URL    string `json:"url"`
		Format string `json:"format"`
		Size   int64  `json:"size_bytes"`
	}
	if json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Size != in.SizeBytes || body.Format != "mp4" || body.URL != "https://files.example/signed" ||
		!strings.Contains(response.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("invalid response")
	}
	if store.key != in.ObjectKey || store.contentType != "video/mp4" || store.ttl != 3*time.Minute || store.calls != 1 || store.reads != 0 {
		t.Fatal("unexpected storage access or lifetime")
	}
	store.signErr = errors.New("signing failed")
	if strings.Contains(read(path, "", 503).Body.String(), "files.example") {
		t.Fatal("failed signature leaked a link")
	}
	store.signErr = nil
	for format, want := range map[string]string{"mov": "video/quicktime", "webm": "video/webm", "mkv": "video/x-matroska", "avi": "video/x-msvideo", "mp3": "audio/mpeg", "ogg": "audio/ogg", "wav": "audio/wav", "m4a": "audio/mp4"} {
		job.SourceFormat = format
		repo.inputs[0].Format = format
		read(path, "", 200)
		if store.contentType != want {
			t.Fatalf("%s: got %s", format, store.contentType)
		}
	}
}
