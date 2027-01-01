package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/search"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func testIndex(t *testing.T, handler http.HandlerFunc) *search.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	token := t.TempDir() + "/token"
	if err := os.WriteFile(token, []byte("test-token"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := map[string]string{"SEARCH_ENABLED": "true", "SEARCH_VECTOR_BACKEND": "pgvector", "SEARCH_URL": server.URL, "SEARCH_TOKEN_FILE": token}
	index, err := search.New(func(key string) string { return cfg[key] })
	if err != nil {
		t.Fatal(err)
	}
	return index
}

type searchFixture struct {
	s     *Server
	repo  *fakeRepo
	store ruleStore
	lib   library.Library
}

func newSearchFixture() searchFixture {
	repo, store := &fakeRepo{}, ruleStore{libraryFake()}
	s, resolver := newTestServer(repo, store, &fakeQueue{})
	lib := library.Library{Client: resolver.client.ID, Store: store}
	s.search = &searchRunner{store: store, wake: make(chan uuid.UUID, 8), removed: make(chan searchRemoval, 8),
		enabled: func(_ context.Context, id uuid.UUID) (bool, error) { return id == lib.Client, nil }}
	return searchFixture{s, repo, store, lib}
}

func (f searchFixture) add(t *testing.T, name, kind string, data []byte) library.Entry {
	t.Helper()
	entry, err := f.lib.Add(t.Context(), library.Entry{Name: name, Kind: kind, Size: int64(len(data))}, func(key string) error {
		return f.store.Upload(t.Context(), key, bytes.NewReader(data), int64(len(data)), "")
	})
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func (f searchFixture) cad() {
	f.s.SetCapabilityCatalog(&fakeCatalog{found: true, match: workerproto.Match{
		CapabilityID: workerproto.FingerprintCapability, CapabilityVersion: 1, ClientOperation: "fingerprint",
		LegacyOperation: "fingerprint", LegacyEngine: "cad", ParameterSchema: []byte("{}")}})
}

func (f searchFixture) send(t *testing.T, method, path string, body []byte, viewer bool, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := authed(httptest.NewRequest(method, "/v1/"+path, bytes.NewReader(body)))
	if viewer {
		r = r.WithContext(context.WithValue(r.Context(), workspaceKey{}, accounts.Session{User: accounts.User{Role: accounts.Viewer}}))
	}
	if body != nil {
		r.Header.Set("X-Octoconv-Filename", "copy.png")
		r.Header.Set("Content-Type", "application/octet-stream")
	}
	w := httptest.NewRecorder()
	f.s.Routes().ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: %d want %d: %s", method, path, w.Code, want, w.Body)
	}
	return w
}
