package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
)

type previewTestRepo struct {
	*sequencedFakeRepo
	ready *jobs.CADPreview
	err   error
	calls int
}

func (r *previewTestRepo) CurrentCADPreview(_ context.Context, job, owner uuid.UUID, attempt int) (*jobs.CADPreview, error) {
	r.calls++
	if job != stageJobID || owner != stageClient.ID || attempt != 1 {
		return nil, errors.New("wrong identity")
	}
	return r.ready, r.err
}

func TestCADPreviewSSE(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		enabled, broken, expired, want bool
	}{
		{"enabled", true, false, false, true},
		{"default", false, false, false, false},
		{"store unavailable", true, true, false, false},
		{"expired", true, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			active := cadJob("active", "render", 3, 4)
			active.Attempts = 1
			if tc.enabled {
				active.Opts = map[string]any{"progressive": true}
			}
			done := *active
			done.Status = "done"
			draft := &jobs.CADPreview{AttemptID: uuid.New(), Size: 512, ExpiresAt: time.Now().Add(time.Minute)}
			if tc.expired {
				draft.ExpiresAt = time.Now().Add(-time.Second)
			}
			repo := &previewTestRepo{sequencedFakeRepo: &sequencedFakeRepo{jobs: []*jobs.Job{active, active, &done}}, ready: draft}
			if tc.broken {
				repo.err = errors.New("unavailable")
			}
			server := newSSETestServer(repo)
			store := &fakeStorage{presignByKey: map[string]string{storage.CADPreviewKey(draft.AttemptID): "https://storage.test/draft"}}
			server.storage = store
			server.presignTTL = time.Hour
			req, cancel := requestForSSE(stageJobID, stageClient)
			defer cancel()
			rec := httptest.NewRecorder()
			server.handleJobEvents(rec, req)
			body := rec.Body.String()
			if !strings.Contains(body, `"status":"done"`) {
				t.Fatal("lost terminal frame")
			}
			if tc.want {
				_, frame, found := strings.Cut(body, "event: preview_ready\ndata: ")
				if !found {
					t.Fatalf("missing preview: %s", body)
				}
				var event struct {
					Expires time.Time `json:"expires_at"`
				}
				if err := json.NewDecoder(strings.NewReader(frame)).Decode(&event); err != nil {
					t.Fatal(err)
				}
				if event.Expires.IsZero() || event.Expires.Nanosecond() != 0 || event.Expires.After(draft.ExpiresAt) {
					t.Fatalf("invalid signed URL expiry %v (draft expires %v)", event.Expires, draft.ExpiresAt)
				}
				if strings.Count(body, "event: preview_ready") != 1 || !strings.Contains(body, "https://storage.test/draft") || store.presignCalls != 1 || store.presignTTLs[0] > time.Minute {
					t.Fatal(body)
				}
			} else if strings.Contains(body, "preview_ready") || store.presignCalls != 0 {
				t.Fatal(body)
			}
			if !tc.enabled && repo.calls != 0 {
				t.Fatal("default job queried draft store")
			}
		})
	}
}
