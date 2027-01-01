package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/library"
)

type expiringKey struct{ client *clients.Client }

func (e *expiringKey) ResolveClient(context.Context, string) (*clients.Client, error) {
	if e.client == nil {
		return nil, auth.ErrInvalidKey
	}
	c := e.client
	e.client = nil
	return c, nil
}

type changedCatalog struct {
	ruleStore
	reads int
	next  []byte
}

func (c *changedCatalog) ReadLibraryIndex(ctx context.Context, id uuid.UUID) ([]byte, string, error) {
	c.reads++
	if c.reads > 1 {
		return c.next, "new", nil
	}
	return c.ruleStore.ReadLibraryIndex(ctx, id)
}

func TestSearchAccessChanges(t *testing.T) {
	for _, tc := range []string{"hidden", "stale", "revoked", "changed", "self", "foreign"} {
		t.Run(tc, func(t *testing.T) {
			f := newSearchFixture()
			a := f.add(t, "source.txt", library.Result, []byte("a"))
			b := f.add(t, "other.txt", library.Result, []byte("a"))
			hidden := f.add(t, "secret.txt", library.Source, []byte("a"))
			want := 503
			switch tc {
			case "hidden":
				b = hidden
			case "stale":
				b.Version = uuid.NewString()
			case "self":
				b = a
			case "foreign":
				b.ID = uuid.NewString()
			case "revoked":
				f.s.resolver = &expiringKey{client: &clients.Client{ID: f.lib.Client}}
				want = 401
			case "changed":
				next := bytes.ReplaceAll(f.store.indexes[f.lib.Client], []byte(b.Version), []byte(uuid.NewString()))
				f.s.storage = &changedCatalog{ruleStore: f.store, next: next}
			}
			f.s.search.index = testIndex(t, func(w http.ResponseWriter, r *http.Request) {
				m := map[string]any{"id": b.ID, "version": b.Version, "match": "duplicate", "score": 1}
				writeJSON(w, 200, map[string]any{"status": "ready", "indexed": 2, "matches": []any{m}})
			})
			w := f.send(t, "GET", "library/"+a.ID+"/similar", nil, true, want)
			if bytes.Contains(w.Body.Bytes(), []byte(b.Name)) {
				t.Fatal("unauthorized metadata")
			}
		})
	}
}

func TestSearchOutage(t *testing.T) {
	f := newSearchFixture()
	f.s.search.index = testIndex(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) })
	data := pngBytesFixture()
	w := f.send(t, "POST", "library/upload", data, false, 201)
	var e library.Entry
	if json.Unmarshal(w.Body.Bytes(), &e) != nil || len(f.s.search.wake) != 1 {
		t.Fatal(w.Body)
	}
	p := "library/" + e.ID
	f.send(t, "GET", p+"/similar", nil, false, 503)
	f.send(t, "POST", "library/search/reindex", nil, false, 503)
	if !bytes.Equal(f.send(t, "GET", p+"/content", nil, false, 200).Body.Bytes(), data) {
		t.Fatal("content")
	}
	f.send(t, "DELETE", p+"?version="+e.Version, nil, false, 204)
	if len(f.s.search.removed) != 1 || (<-f.s.search.removed).file.Version != e.Version {
		t.Fatal("missing delete")
	}
}
