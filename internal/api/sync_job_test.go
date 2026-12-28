package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/jobs"
)

func submitSync(t *testing.T, srv *Server, query string) *httptest.ResponseRecorder {
	t.Helper()
	body, ct := multipartBody(t, "in.png", "webp", pngBytesFixture())
	req := authed(httptest.NewRequest(http.MethodPost, "/v1/jobs/sync"+query, body))
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rec, req)
	return rec
}

func TestSyncJobResult(t *testing.T) {
	id := uuid.New()
	repo := &fakeRepo{createdID: id, outputs: []jobs.Output{
		{Role: "thumbnail", ObjectKey: "poster"},
		{Role: jobs.OutputRolePrimary, ObjectKey: "result", SizeBytes: 4, Filename: "one.webp", ContentType: "image/webp"},
	}}
	store := &repeatStoreFake{dataByKey: map[string][]byte{"result": []byte("done")}}
	srv, client := newTestServer(repo, store, &fakeQueue{})
	srv.SetCapabilityCatalog(imageCatalog())
	repo.getJob = &jobs.Job{ID: id, ClientID: client.client.ID, Status: jobs.StatusDone}
	rec := submitSync(t, srv, "")
	if rec.Code != 200 || rec.Body.String() != "done" || rec.Header().Get("Content-Type") != "image/webp" ||
		rec.Header().Get("Content-Disposition") != "attachment; filename=one.webp" || rec.Header().Get("Content-Length") != "4" ||
		rec.Header().Get("Cache-Control") != "private, no-store" || rec.Header().Get("Location") != "/v1/jobs/"+id.String() ||
		repo.preAdmitCalls != 1 || store.reads != 1 {
		t.Fatalf("result %d %s %v", rec.Code, rec.Body, rec.Header())
	}
}

func TestSyncJobAdmission(t *testing.T) {
	for _, q := range []string{"?wait=-1", "?wait=31", "?wait=0&wait=1", "?wait=1.2", "?wait=", "?invalid=1", "?wait=%zz"} {
		t.Run(q, func(t *testing.T) {
			repo := &fakeRepo{}
			srv, _ := newTestServer(repo, &fakeStorage{}, &fakeQueue{})
			if rec := submitSync(t, srv, q); rec.Code != 400 || repo.preAdmitCalls != 0 {
				t.Fatalf("result %d %s", rec.Code, rec.Body)
			}
		})
	}
	srv, _ := newTestServer(&fakeRepo{}, &fakeStorage{}, &fakeQueue{})
	rec := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rec, authed(httptest.NewRequest("POST", "/v1/jobs/sync", nil)))
	if rec.Code != 400 || rec.Header().Get("Location") != "" {
		t.Fatalf("malformed %d %s", rec.Code, rec.Body)
	}
}

func TestSyncJobStates(t *testing.T) {
	for _, tt := range []struct {
		name, query, status string
		code                int
	}{
		{"async", "?wait=0", jobs.StatusDone, 202}, {"saturated", "", jobs.StatusActive, 202},
		{"failed", "", jobs.StatusFailed, 409}, {"canceled", "", jobs.StatusCanceled, 409},
		{"no primary", "", jobs.StatusDone, 503}, {"other client", "", jobs.StatusDone, 404}, {"database down", "", jobs.StatusActive, 503},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id := uuid.New()
			repo := &fakeRepo{createdID: id}
			store := &repeatStoreFake{}
			srv, client := newTestServer(repo, store, &fakeQueue{})
			srv.SetCapabilityCatalog(imageCatalog())
			repo.getJob = &jobs.Job{ID: id, ClientID: client.client.ID, Status: tt.status}
			switch tt.name {
			case "other client":
				repo.getJob.ClientID = uuid.New()
			case "database down":
				repo.getErr = errors.New("unavailable")
			case "saturated":
				for range cap(srv.syncSlots) {
					srv.syncSlots <- struct{}{}
				}
			}
			rec := submitSync(t, srv, tt.query)
			if rec.Code != tt.code || store.reads != 0 || rec.Header().Get("Location") != "/v1/jobs/"+id.String() {
				t.Fatalf("result %d %s", rec.Code, rec.Body)
			}
			if rec.Code == 202 || rec.Code == 409 {
				var got struct {
					ID     uuid.UUID `json:"job_id"`
					Status string    `json:"status"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.ID != id ||
					rec.Code == 409 && got.Status != tt.status || rec.Code == 202 && rec.Header().Get("Retry-After") == "" {
					t.Fatalf("result %v %s", err, rec.Body)
				}
			}
		})
	}
}

func TestSyncJobPollingDeadline(t *testing.T) {
	id := uuid.New()
	repo := &fakeRepo{}
	srv, client := newTestServer(repo, &fakeStorage{}, &fakeQueue{})
	repo.getJob = &jobs.Job{ID: id, ClientID: client.client.ID, Status: jobs.StatusQueued}
	job, err := srv.waitForJob(t.Context(), id, client.client.ID, time.Millisecond)
	if err != nil || job != nil {
		t.Fatalf("timeout %v %v", job, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := srv.waitForJob(ctx, id, client.client.ID, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel %v", err)
	}
}
