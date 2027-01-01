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
	"github.com/tileforge/octoconv/internal/accounts"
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

type syncDeadlineWriter struct {
	*httptest.ResponseRecorder
	srv             *Server
	deadline        time.Time
	flushedWithSlot bool
}

func (w *syncDeadlineWriter) SetWriteDeadline(value time.Time) error {
	w.deadline = value
	return nil
}

func (w *syncDeadlineWriter) Flush() {
	w.flushedWithSlot = w.Body.Len() == 4 && w.deadline.After(time.Now()) && len(w.srv.syncSlots) > 0
	w.ResponseRecorder.Flush()
}

func TestSyncJobTransfer(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail bool
		data string
		want int
	}{
		{"small buffered result", false, "done", 200},
		{"first read failed", true, "", 503},
		{"truncated first block", false, "ab", 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.New()
			repo := &fakeRepo{createdID: id, outputs: []jobs.Output{{Role: jobs.OutputRolePrimary, ObjectKey: "result", SizeBytes: 4, ContentType: "image/webp"}}}
			store := &repeatStoreFake{streamFailure: tc.fail, data: []byte(tc.data)}
			srv, client := newTestServer(repo, store, &fakeQueue{})
			srv.SetCapabilityCatalog(imageCatalog())
			repo.getJob = &jobs.Job{ID: id, ClientID: client.client.ID, Status: jobs.StatusDone}
			body, mime := multipartBody(t, "in.png", "webp", pngBytesFixture())
			req := authed(httptest.NewRequest(http.MethodPost, "/v1/jobs/sync", body))
			req.Header.Set("Content-Type", mime)
			rec := &syncDeadlineWriter{ResponseRecorder: httptest.NewRecorder(), srv: srv}
			srv.Routes().ServeHTTP(rec, req)
			if rec.Code != tc.want || rec.Header().Get("Location") != "/v1/jobs/"+id.String() || len(srv.syncSlots) != 0 {
				t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
			}
			if tc.want == 200 && (!rec.flushedWithSlot || !rec.deadline.IsZero()) {
				t.Fatal("final flush was not protected by the deadline and slot")
			}
			if tc.want == 503 && (rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Content-Disposition") != "") {
				t.Fatal("committed result headers on failed read")
			}
		})
	}
}

// A waiting request must never hold a multipart intake slot. The regular
// 202 path has the opposite invariant, checked in spill_slots_test.go.
type checkingWaitRepo struct {
	fakeRepo
	check func()
}

func (r *checkingWaitRepo) Get(ctx context.Context, id uuid.UUID) (*jobs.Job, error) {
	r.check()
	return r.fakeRepo.Get(ctx, id)
}
func TestSyncJobPollAfterIntake(t *testing.T) {
	id := uuid.New()
	repo := &checkingWaitRepo{fakeRepo: fakeRepo{createdID: id}}
	srv, client := newTestServer(repo, &fakeStorage{}, &fakeQueue{})
	srv.SetCapabilityCatalog(imageCatalog())
	repo.getJob = &jobs.Job{ID: id, ClientID: client.client.ID, Status: jobs.StatusCanceled}
	checked := false
	repo.check = func() {
		checked = true
		if len(srv.createIntakeSem) != 0 || len(srv.syncSlots) != 1 {
			t.Fatal("polling inside the wrong slot")
		}
	}
	if rec := submitSync(t, srv, ""); rec.Code != 409 || !checked {
		t.Fatalf("reply %d, poll observed %v", rec.Code, checked)
	}
}

func TestSyncJobDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		store  Storage
		viewer bool
		want   string
	}{
		{"writer with streaming storage", &repeatStoreFake{}, false, "v1"},
		{"viewer", &repeatStoreFake{}, true, ""},
		{"no storage reader", &fakeStorage{}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newTestServer(&fakeRepo{}, tc.store, &fakeQueue{})
			req := authed(httptest.NewRequest(http.MethodGet, "/v1/formats", nil))
			if tc.viewer {
				req = req.WithContext(context.WithValue(req.Context(), workspaceKey{}, accounts.Session{User: accounts.User{Role: accounts.Viewer}}))
			}
			rec := httptest.NewRecorder()
			srv.Routes().ServeHTTP(rec, req)
			if got := rec.Header().Get("X-Octoconv-Sync-Jobs"); rec.Code != 200 || got != tc.want {
				t.Fatalf("formats status %d, sync jobs %q, want %q", rec.Code, got, tc.want)
			}
		})
	}
}
