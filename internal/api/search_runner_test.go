package api

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/search"
)

func TestSearchRunner(t *testing.T) {
	step := readCADFixture(t, "public/2020_corner_bracket-Corner.step")
	for _, tc := range []struct {
		name  string
		delay int
	}{
		{"submit", 2}, {"quota", 30}, {"hash only", 0}, {"failed", -1}, {"wrong owner", -1}, {"stale", 30}, {"pending", 2}, {"bad bytes", -1}, {"short", 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSearchFixture()
			owner := f.lib.Client
			raw := step
			if tc.name == "bad bytes" {
				raw = []byte("not a model")
			}
			entry := f.add(t, "part.stp", library.Upload, raw)
			if tc.name == "short" {
				f.store.dataByKey[f.lib.Key(entry.ID)] = []byte("short")
			}
			cad := tc.name != "hash only"
			if cad {
				f.cad()
			}
			lease := uuid.New()
			item := search.Item{Ref: search.Ref{ID: entry.ID, Version: entry.Version}, Lease: lease, NeedHash: true, NeedCAD: cad}
			switch tc.name {
			case "quota":
				f.repo.preAdmitErr = jobs.ErrDailyBytesLimit
			case "pending", "failed", "wrong owner":
				job := &jobs.Job{ID: uuid.New(), ClientID: owner, Status: jobs.StatusActive}
				if tc.name == "failed" {
					job.Status = jobs.StatusFailed
				}
				if tc.name == "wrong owner" {
					job.ClientID = uuid.New()
				}
				f.repo.getJob = job
				item.JobID = &job.ID
			}
			completed := make(chan search.Completion, 1)
			f.s.search.index = testIndex(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/claim") {
					var c struct {
						Files []search.File
						CAD   bool
					}
					if json.NewDecoder(r.Body).Decode(&c) != nil || c.CAD != cad || len(c.Files) != 1 || !c.Files[0].Step {
						t.Error("claim")
					}
					writeJSON(w, 200, map[string]any{"item": item})
					return
				}
				var out search.Completion
				if json.NewDecoder(r.Body).Decode(&out) != nil {
					t.Error("invalid completion")
				}
				completed <- out
				if tc.name == "stale" {
					w.WriteHeader(409)
					return
				}
				w.WriteHeader(204)
			})
			more, delay := f.s.dispatchSearch(t.Context(), owner)
			if delay != tc.delay || more != (tc.name != "stale") || len(completed) != 1 {
				t.Fatalf("more=%t delay=%d completed=%d", more, delay, len(completed))
			}
			out := <-completed
			if out.Lease != lease || (tc.name != "short" && out.SHA256 != fmt.Sprintf("%x", sha256.Sum256(raw))) || (tc.name == "short" && out.SHA256 != "") {
				t.Errorf("bad completion %+v", out)
			}
			if tc.name == "submit" && (f.repo.created == nil || f.repo.created.ClientID != owner || f.repo.created.Operation != "fingerprint" || f.repo.preAdmitCalls != 2 || out.JobID == nil || *out.JobID != f.repo.createdID) {
				t.Error("invalid job admission")
			}
			if item.JobID != nil && (f.repo.created != nil || (out.JobID != nil) != (tc.name == "pending")) {
				t.Error("replayed a pending job")
			}
		})
	}
}
