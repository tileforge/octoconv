//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/presets"
	"github.com/tileforge/octoconv/internal/workerproto"
)

const clientPath = "/v1/system/clients"

type adminFixture struct {
	http.Handler
	repo     *clients.Repo
	jobs     *jobs.Repo
	operator uuid.UUID
	token    string
	salt     []byte
}

func setupClientAdmin(t *testing.T) adminFixture {
	t.Helper()
	pool := workerAdminPool(t)
	repo := clients.NewRepo(pool)
	records := jobs.NewRepo(pool)
	salt := []byte("integration-test")
	raw, err := auth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	id, err := repo.Create(t.Context(), "operator", auth.HashKey(salt, raw))
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := newTestServer(records, &fakeStorage{}, &fakeQueue{})
	srv.resolver = auth.NewResolver(repo, salt)
	srv.operators = map[uuid.UUID]struct{}{id: {}}
	srv.SetClientAdmin(repo, salt)
	srv.SetAuditLog(audit.NewStore(pool))
	srv.usageRepo = records
	srv.SetWorkerAdmin(workerproto.NewRepo(pool))
	srv.presetAdmin = presets.NewRepo(pool)
	return adminFixture{srv.Routes(), repo, records, id, raw, salt}
}

func (a adminFixture) call(t *testing.T, raw, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if raw != "" {
		req.Header.Set("Authorization", "ApiKey "+raw)
	}
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s returned %d, want %d", method, path, rec.Code, want)
	}
	if want < 300 && strings.HasPrefix(path, clientPath) && !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("cacheable admin response")
	}
	return rec
}

type issuedCredential struct {
	Client uuid.UUID `json:"client_id"`
	Key    string    `json:"key_id"`
	Name   string    `json:"key_name"`
	Secret string    `json:"api_key"`
}

func (a adminFixture) issue(t *testing.T, path, name string) issuedCredential {
	t.Helper()
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		t.Fatal(err)
	}
	rec := a.call(t, a.token, "POST", path, string(body), 201)
	var key issuedCredential
	if json.Unmarshal(rec.Body.Bytes(), &key) != nil || key.Secret == "" || key.Client == uuid.Nil || key.Key == "" || key.Name == "" {
		t.Fatal("incomplete issued credential")
	}
	return key
}
