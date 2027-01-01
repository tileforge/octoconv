package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/clients"
)

type unavailableKey struct{}

func (unavailableKey) ResolveClient(context.Context, string) (*clients.Client, error) {
	return nil, context.DeadlineExceeded
}

func TestSearchRecheckFailures(t *testing.T) {
	f := newSearchFixture()
	f.s.resolver = unavailableKey{}
	pool, err := pgxpool.New(t.Context(), "postgres://localhost/test?pool_min_conns=0")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	f.s.accounts = accounts.New(pool, nil)
	for _, tc := range []struct {
		name, cookie string
		want         int
	}{
		{"key lookup unavailable", "", 503},
		{"session lookup unavailable", strings.Repeat("a", 43), 503},
		{"invalid session", "expired", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/v1/library", nil)
			if tc.cookie == "" {
				r = authed(r)
			} else {
				session := accounts.Session{SessionID: uuid.New()}
				r = r.WithContext(context.WithValue(r.Context(), workspaceKey{}, session))
				r.AddCookie(&http.Cookie{Name: browserCookie, Value: tc.cookie})
			}
			w := httptest.NewRecorder()
			if f.s.searchAuthorized(w, r, f.lib) || w.Code != tc.want {
				t.Fatalf("recheck returned %d, want %d", w.Code, tc.want)
			}
		})
	}
}
