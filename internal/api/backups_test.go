package api

import (
	"context"
	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/backups"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBackupAccess(t *testing.T) {
	srv, resolver := newTestServer(&fakeRepo{}, &fakeStorage{}, &fakeQueue{})
	router := srv.Routes()
	call := func(method, body string, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authed(httptest.NewRequest(method, "/v1/system/backups", strings.NewReader(body))))
		if rec.Code != want {
			t.Fatalf("%s status %d, want %d: %s", method, rec.Code, want, rec.Body.String())
		}
	}
	call("GET", "", 404)
	srv.SetBackups(new(backups.Manager))
	call("GET", "", 404)
	call("POST", "{}", 404)
	srv.operators = map[uuid.UUID]struct{}{resolver.client.ID: {}}
	call("GET", "", 200)
	call("POST", `{"action":"create","archive":"","revision":"rev","confirm":true}`, 503)
	call("POST", `{"action":"create","archive":"","revision":"rev","confirm":false}`, 422)
	call("POST", `{"action":"restore","archive":"","revision":"rev","confirm":true}`, 422)
	call("POST", `{"action":"verify","archive":"","revision":"rev","confirm":true,"identity":"/tmp/key"}`, 400)
	call("PUT", `{"daily":true,"at":"03:00","keep":1,"max_age_hours":36,"revision":"rev","confirm":true}`, 422)
	call("PUT", `{"daily":false,"at":"03:00","keep":0,"max_age_hours":0,"revision":"rev","confirm":true}`, 503)
	for _, role := range []string{accounts.Operator, accounts.Member, accounts.Viewer, accounts.Admin} {
		req := authedClientRequest("GET", "/v1/system/backups", resolver.client)
		req = req.WithContext(context.WithValue(req.Context(), workspaceKey{}, accounts.Session{User: accounts.User{Role: role}}))
		rec := httptest.NewRecorder()
		srv.requireOperator(http.HandlerFunc(srv.handleBackups)).ServeHTTP(rec, req)
		if (rec.Code == 200) != (role == accounts.Admin) {
			t.Fatalf("role %s got %d", role, rec.Code)
		}
	}
}
