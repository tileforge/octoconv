package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/workerinstall"
)

func TestWorkerPackageAccess(t *testing.T) {
	srv, resolver := newTestServer(&fakeRepo{}, &fakeStorage{}, &fakeQueue{})
	router := srv.Routes()
	const path = "/v1/system/worker-packages"
	call := func(method, body string, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authed(httptest.NewRequest(method, path, strings.NewReader(body))))
		if rec.Code != want {
			t.Fatalf("%s: got %d want %d: %s", method, rec.Code, want, rec.Body.String())
		}
	}
	call("GET", "", 404)
	srv.SetWorkerInstaller(new(workerinstall.Manager))
	call("GET", "", 404)
	call("POST", "{}", 404)
	srv.operators = map[uuid.UUID]struct{}{resolver.client.ID: {}}
	call("GET", "", 200)
	call("POST", `{"action":"install","profile":"cad","revision":"rev","image":"other"}`, 400)
	call("POST", `{"action":"install","profile":"cad","revision":"rev"}`, 503)
	for _, role := range []string{accounts.Operator, accounts.Member, accounts.Viewer, accounts.Admin} {
		req := authedClientRequest("GET", path, resolver.client)
		session := accounts.Session{User: accounts.User{Role: role}}
		req = req.WithContext(context.WithValue(req.Context(), workspaceKey{}, session))
		w := httptest.NewRecorder()
		srv.requireOperator(http.HandlerFunc(srv.handleWorkerPackages)).ServeHTTP(w, req)
		if (w.Code == 200) != (role == accounts.Admin) {
			t.Fatalf("role %s: %d", role, w.Code)
		}
	}
}
