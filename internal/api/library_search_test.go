package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/search"
)

func TestLibrarySearch(t *testing.T) {
	f := newSearchFixture()
	data := []byte("same bytes")
	hidden := f.add(t, "secret.STP", library.Source, data)
	source := f.add(t, "source.step", library.Result, data)
	copy := f.add(t, "renamed.stp", library.Result, data)
	f.add(t, "data.txt", library.Result, data)
	path := "library/" + source.ID + "/similar"
	header := "X-Octoconv-Library-Search"
	run := f.s.search
	f.s.search = nil
	if f.send(t, "GET", "formats", nil, false, 200).Header().Get(header) != "" {
		t.Error("advertised while disabled")
	}
	f.send(t, "GET", path, nil, false, 503)
	f.s.search = run
	if f.send(t, "GET", "formats", nil, true, 200).Header().Get(header) != "v1" {
		t.Fatal("missing capability")
	}
	f.send(t, "GET", "library/"+hidden.ID+"/similar", nil, true, 404)
	f.send(t, "GET", "library/"+uuid.NewString()+"/similar", nil, false, 404)
	for _, invalid := range []string{"limit=0", "limit=21", "mode=other", "mode=", "limit=1&limit=20"} {
		f.send(t, "GET", path+"?"+invalid, nil, false, 400)
	}
	f.send(t, "POST", "library/search/reindex", nil, true, 404)
	f.send(t, "POST", "library/search/reindex", data, false, 400)
	f.s.search.index = testIndex(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/reset") && string(body) == "{}" {
			w.WriteHeader(204)
			return
		}
		var q search.Query
		if json.Unmarshal(body, &q) != nil || q.ID != source.ID || q.Version != source.Version ||
			r.URL.Path != "/v1/clients/"+f.lib.Client.String()+"/query" || bytes.Contains(body, []byte(hidden.ID)) || bytes.Contains(body, []byte(copy.Name)) {
			t.Errorf("invalid query scope: %s", body)
		}
		match := map[string]any{"id": copy.ID, "version": copy.Version, "match": "duplicate", "score": 1}
		switch q.Mode {
		case "duplicates":
			if len(q.Files) != 3 || q.Limit != 10 {
				t.Errorf("default query %+v", q)
			}
		case "size", "shape":
			if len(q.Files) != 2 || !q.Files[0].Step || !q.Files[1].Step || q.Limit != 1 {
				t.Errorf("geometry query %+v", q)
			}
			match["match"], match["scale"], match["holes_delta"] = "similar", 2, 0
		default:
			t.Error("unknown mode")
		}
		writeJSON(w, 200, map[string]any{"status": "ready", "indexed": 2, "matches": []any{match}})
	})
	read := func(suffix string) libraryResults {
		w := f.send(t, "GET", path+suffix, nil, true, 200)
		var out libraryResults
		if json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Indexed != 2 || strings.Contains(w.Body.String(), "library/") || strings.Contains(w.Body.String(), "sha256") {
			t.Fatal(w.Body)
		}
		return out
	}
	if out := read(""); out.Total != 3 || len(out.Matches) != 1 || out.Matches[0].File.Name != copy.Name || out.Matches[0].Match != "duplicate" {
		t.Fatal(out)
	}
	if out := read("?mode=size&limit=1"); out.Status != "unavailable" || len(out.Matches) != 0 {
		t.Fatal(out)
	}
	f.cad()
	if out := read("?mode=shape&limit=1"); out.Total != 2 || len(out.Matches) != 1 || *out.Matches[0].Scale != 2 || *out.Matches[0].HolesDelta != 0 {
		t.Fatal(out)
	}
	if w := f.send(t, "POST", "library/search/reindex", nil, false, 202); !strings.Contains(w.Body.String(), "indexing") || len(run.wake) != 1 {
		t.Fatal(w.Body)
	}
}
