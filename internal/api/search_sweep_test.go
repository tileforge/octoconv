package api

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/search"
)

func TestSearchSweepCancellation(t *testing.T) {
	f := newSearchFixture()
	f.add(t, "file.txt", library.Upload, []byte("test"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	seen := make(chan struct{}, 1)
	client := testIndex(t, func(w http.ResponseWriter, r *http.Request) {
		seen <- struct{}{}
		writeJSON(w, 200, map[string]any{"item": nil})
	})
	done := f.s.StartLibrarySearch(ctx, client, f.s.search.enabled, nil)
	select {
	case <-seen:
	case <-time.After(3 * time.Second):
		t.Fatal("missing startup sweep")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("runner did not stop")
	}
}

func TestSearchNoPartialReconcile(t *testing.T) {
	f := newSearchFixture()
	f.add(t, "file.txt", library.Upload, []byte("test"))
	f.s.search.index = testIndex(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unsafe claim") })
	f.s.dispatchSearch(t.Context(), uuid.New())
	f.store.indexes[f.lib.Client] = []byte(`{"schema":1,"entries":{}`)
	f.s.dispatchSearch(t.Context(), f.lib.Client)
}

func TestSearchScheduledPoll(t *testing.T) {
	f := newSearchFixture()
	entry := f.add(t, "file.stp", library.Upload, []byte("test"))
	f.cad()
	id := uuid.New()
	f.repo.getJob = &jobs.Job{ID: id, ClientID: f.lib.Client, Status: jobs.StatusActive}
	seen := make(chan time.Time, 2)
	var calls atomic.Int32
	client := testIndex(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/complete") {
			seen <- time.Now()
			w.WriteHeader(204)
			return
		}
		switch calls.Add(1) {
		case 1:
			writeJSON(w, 200, map[string]any{"item": search.Item{Ref: search.Ref{ID: entry.ID, Version: entry.Version}, Lease: uuid.New(), NeedCAD: true, JobID: &id}})
		case 3:
			seen <- time.Now()
			fallthrough
		default:
			writeJSON(w, 200, map[string]any{"item": nil})
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := f.s.StartLibrarySearch(ctx, client, f.s.search.enabled, nil)
	defer func() { cancel(); <-done }()
	wait := func() time.Time {
		select {
		case now := <-seen:
			return now
		case <-time.After(5 * time.Second):
			t.Fatal("missing poll")
			return time.Time{}
		}
	}
	submitted := wait()
	if wait().Sub(submitted) < 2*time.Second || f.repo.created != nil {
		t.Fatal("replayed or premature job poll")
	}
}
