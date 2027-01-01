//go:build integration

package api

import (
	"encoding/json"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/search"
)

// Run only against a disposable private service. Each test uses a fresh tenant.
func TestSearchServiceContract(t *testing.T) {
	if os.Getenv("OCTOCONV_TEST_SEARCH") != "1" {
		t.Skip("requires disposable Search")
	}
	ctx := t.Context()
	index, err := search.New(os.Getenv)
	if err != nil || index == nil {
		t.Fatalf("search setup: %v", err)
	}
	f := newSearchFixture()
	f.s.search.index = index
	id := f.lib.Client
	defer index.Reset(ctx, id)
	a := f.add(t, "first.txt", library.Result, []byte("renamed"))
	b := f.add(t, "second.txt", library.Result, []byte("renamed"))
	f.add(t, "private.txt", library.Upload, []byte("renamed"))
	var workers sync.WaitGroup
	var completed atomic.Int32
	for range 3 {
		workers.Go(func() {
			// A competing claim can observe no eligible row at transaction start.
			// Like the runner, drain one turn at a time while more work is due.
			for range 4 {
				more, delay := f.s.dispatchSearch(ctx, id)
				if delay != 0 {
					t.Errorf("unexpected retry %d", delay)
				}
				if !more {
					return
				}
				completed.Add(1)
			}
		})
	}
	workers.Wait()
	if completed.Load() != 3 {
		t.Fatalf("completed %d claims", completed.Load())
	}
	check := func(name string) {
		t.Helper()
		w := f.send(t, "GET", "library/"+a.ID+"/similar?limit=1", nil, true, 200)
		var out libraryResults
		if json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Total != 2 || out.Indexed != 2 || len(out.Matches) != 1 || out.Matches[0].File.Name != name {
			t.Fatal(w.Body)
		}
	}
	check(b.Name)
	b, err = f.lib.Update(ctx, b.ID, b.Version, "edited.txt", "", false)
	if err != nil {
		t.Fatal(err)
	}
	f.s.dispatchSearch(ctx, id)
	check(b.Name)
	if err := f.lib.Delete(ctx, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	if err := index.Forget(ctx, id, search.Ref{ID: b.ID, Version: b.Version}); err != nil {
		t.Fatal(err)
	}
	f.send(t, "POST", "library/search/reindex", nil, false, 202)
	if more, _ := f.s.dispatchSearch(ctx, id); !more {
		t.Fatal("empty rebuild")
	}
}
