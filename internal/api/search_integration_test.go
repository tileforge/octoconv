//go:build integration

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/library"
)

func TestSearchSessionExpiresDuringQuery(t *testing.T) {
	ctx := t.Context()
	pool := isolatedAdminPool(t)
	owners := clients.NewRepo(pool)
	id, err := owners.Create(ctx, "viewer-client", "test-key")
	if err != nil {
		t.Fatal(err)
	}
	operators := map[uuid.UUID]struct{}{id: {}}
	store := accounts.New(pool, operators)
	if err := store.Create(ctx, accounts.Actor{ClientID: id}, id, "visitor", accounts.Viewer, testPassword); err != nil {
		t.Fatal(err)
	}
	session, token, err := store.Login(ctx, "visitor", testPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	f := newSearchFixture()
	f.lib.Client = id
	source := f.add(t, "a.png", library.Result, []byte("a"))
	if err := f.s.SetWorkspace(store, browserOrigin); err != nil {
		t.Fatal(err)
	}
	f.s.search.index = testIndex(t, func(w http.ResponseWriter, r *http.Request) {
		if err := store.Logout(ctx, session.SessionID); err != nil {
			t.Error(err)
		}
		writeJSON(w, 200, map[string]any{"status": "ready", "indexed": 1, "matches": []any{}})
	})
	r := httptest.NewRequest("GET", "/v1/library/"+source.ID+"/similar", nil)
	r.AddCookie(&http.Cookie{Name: browserCookie, Value: token})
	r.Header.Set("Authorization", "Session "+session.SessionID.String())
	w := httptest.NewRecorder()
	f.s.Routes().ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatalf("revoked session got %d", w.Code)
	}
}
