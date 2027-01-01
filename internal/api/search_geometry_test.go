//go:build integration

package api

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/search"
	"github.com/tileforge/octoconv/internal/storage"
)

// Preserve job IDs over restart, then consume the same validated primary
// output shape Core receives from a protocol worker.
func TestSearchGeometryContract(t *testing.T) {
	if os.Getenv("OCTOCONV_TEST_SEARCH") != "1" {
		t.Skip("requires disposable Search")
	}
	ctx := t.Context()
	index, err := search.New(os.Getenv)
	if err != nil || index == nil {
		t.Fatalf("search setup: %v", err)
	}
	f := newSearchFixture()
	f.cad()
	f.s.search.index = index
	id := f.lib.Client
	defer index.Reset(ctx, id)
	a := f.add(t, "first.step", library.Result, []byte("first"))
	b := f.add(t, "scaled.stp", library.Result, []byte("second"))
	files := searchFiles(map[string]library.Entry{a.ID: a, b.ID: b}, false)
	job := uuid.New()
	for range 2 {
		item, err := index.Claim(ctx, id, files, true)
		if err != nil || item == nil || !item.NeedCAD || !item.NeedHash {
			t.Fatalf("claim: %v", err)
		}
		out := search.Completion{Ref: item.Ref, Lease: item.Lease}
		if item.ID == a.ID {
			out.SHA256 = strings.Repeat("a", 64)
			out.JobID = &job
			out.RetrySeconds = 2
		} else {
			out.SHA256 = strings.Repeat("b", 64)
			out.Fingerprint = []byte(`{"schema_version":1,"volume_mm3":96000,"area_mm2":25600,"solids":1,"moments_mm2":[200,400,480],"holes":[]}`)
		}
		if err := index.Complete(ctx, id, out); err != nil {
			t.Fatal(err)
		}
	}
	raw := []byte(`{"schema_version":1,"volume_mm3":12000,"area_mm2":6400,"solids":1,"moments_mm2":[50,100,120],"holes":[]}`)
	key := storage.AcceptedOutputKey(job, uuid.New(), 0, strings.Repeat("d", 64))
	f.repo.getJob = &jobs.Job{ID: job, ClientID: id, Status: jobs.StatusDone, Operation: "fingerprint", Engine: "cad", SourceFormat: "step", TargetFormat: "json"}
	f.repo.outputs = []jobs.Output{{ObjectKey: key, Role: jobs.OutputRolePrimary, Format: "json", SizeBytes: int64(len(raw))}}
	f.store.dataByKey[key] = raw
	time.Sleep(2100 * time.Millisecond)
	if more, delay := f.s.dispatchSearch(ctx, id); !more || delay != 0 || f.repo.created != nil {
		t.Fatal("did not resume")
	}
	for _, mode := range []string{"size", "shape"} {
		w := f.send(t, "GET", "library/"+a.ID+"/similar?mode="+mode, nil, true, 200)
		var res libraryResults
		if json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Total != 2 || res.Indexed != 2 || len(res.Matches) != 1 {
			t.Fatal(w.Body)
		}
		m := res.Matches[0]
		if m.Match != "similar" || m.Scale == nil || math.Abs(*m.Scale-2) > 1e-6 || (m.Score > 0.999) != (mode == "shape") {
			t.Fatal(w.Body)
		}
	}
}
