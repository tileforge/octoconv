package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/search"
)

type unavailableAfterAdmission struct {
	ruleStore
	repo *fakeRepo
}

func (s unavailableAfterAdmission) ReadLibraryIndex(ctx context.Context, id uuid.UUID) ([]byte, string, error) {
	if s.repo.created != nil {
		return nil, "", errors.New("catalog temporarily unavailable")
	}
	return s.ruleStore.ReadLibraryIndex(ctx, id)
}

func TestSearchAdmissionSurvivesCatalogFailure(t *testing.T) {
	f := newSearchFixture()
	f.cad()
	step := readCADFixture(t, "public/2020_corner_bracket-Corner.step")
	e := f.add(t, "part.stp", library.Upload, step)
	f.s.search.store = unavailableAfterAdmission{f.store, f.repo}
	item := search.Item{Ref: search.Ref{ID: e.ID, Version: e.Version}, Lease: uuid.New(), NeedHash: true, NeedCAD: true}
	completed := make(chan search.Completion, 1)
	f.s.search.index = testIndex(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/claim"):
			writeJSON(w, 200, map[string]any{"item": item})
		case strings.HasSuffix(r.URL.Path, "/complete"):
			var out search.Completion
			if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
				t.Error(err)
			}
			completed <- out
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	more, delay := f.s.dispatchSearch(t.Context(), f.lib.Client)
	if more || delay != searchRetry || len(completed) != 1 || f.repo.created == nil {
		t.Fatalf("more=%v delay=%d completed=%d created=%v", more, delay, len(completed), f.repo.created != nil)
	}
	out := <-completed
	if out.Ref != item.Ref || out.Lease != item.Lease || out.JobID == nil || *out.JobID != f.repo.createdID ||
		out.RetrySeconds != searchRetry || out.SHA256 != fmt.Sprintf("%x", sha256.Sum256(step)) || len(out.Fingerprint) != 0 {
		t.Fatalf("expected the digest and pending job under the original lease, got %+v", out)
	}
}
