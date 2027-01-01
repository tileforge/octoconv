//go:build integration

package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/clients"
)

func TestSystemClientsGuard(t *testing.T) {
	a := setupClientAdmin(t)
	client := a.issue(t, clientPath, "Demo")
	path := clientPath + "/" + client.Client.String()
	op := clientPath + "/" + a.operator.String()
	if !a.account(t, a.operator).Operator {
		t.Fatal("missing operator marker")
	}
	const flag = "X-Octoconv-Clients"
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "v1" || a.call(t, client.Secret, "GET", "/v1/formats", "", 200).Header().Get(flag) != "" {
		t.Fatal("wrong discovery")
	}
	for _, tc := range []struct{ method, path, body string }{
		{"GET", clientPath, ""}, {"POST", clientPath, `{"name":"New"}`},
		{"POST", path + "/keys", `{"name":"New"}`}, {"DELETE", path + "/keys/primary", ""},
		{"PUT", path + "/access", `{"enabled":false}`},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			a.call(t, "", tc.method, tc.path, tc.body, 401)
			a.call(t, client.Secret, tc.method, tc.path, tc.body, 404)
			if strings.HasPrefix(tc.path, path) {
				a.call(t, a.token, tc.method, strings.Replace(tc.path, path, op, 1), tc.body, 409)
			}
		})
	}
	for _, tc := range []struct {
		title, method, url, body string
		status                   int
	}{
		{"reserved", "POST", path + "/keys", `{"name":"SeCoNdArY"}`, 422},
		{"missing", "POST", clientPath + "/" + uuid.NewString() + "/keys", `{"name":"New"}`, 404},
		{"null", "PUT", path + "/access", `{"enabled":null}`, 400},
		{"duplicate", "PUT", path + "/access", `{"enabled":true,"enabled":false}`, 400},
		{"extra", "POST", clientPath, `{"name":"x","operator":true}`, 400},
		{"trailing", "POST", clientPath, `{"name":"x"} {}`, 400},
		{"blank", "POST", clientPath, `{"name":" "}`, 422},
		{"long", "POST", clientPath, `{"name":"` + strings.Repeat("x", 81) + `"}`, 422},
		{"oversized", "POST", clientPath, `{"name":"x"}` + strings.Repeat(" ", smallBodyMaxBytes), 400},
	} {
		t.Run(tc.title, func(t *testing.T) { a.call(t, a.token, tc.method, tc.url, tc.body, tc.status) })
	}
	a.call(t, client.Secret, "GET", "/v1/formats", "", 200)
}

func (a adminFixture) account(t *testing.T, id uuid.UUID, secrets ...string) clients.Account {
	t.Helper()
	rec := a.call(t, a.token, "GET", clientPath, "", 200)
	for _, raw := range append(secrets, a.token) {
		if strings.Contains(rec.Body.String(), raw) || strings.Contains(rec.Body.String(), auth.HashKey(a.salt, raw)) {
			t.Fatal("leaked credential")
		}
	}
	var data struct {
		Clients []clients.Account `json:"clients"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &data) != nil {
		t.Fatal("invalid account list")
	}
	for _, row := range data.Clients {
		if row.ID == id {
			return row
		}
	}
	t.Fatal("missing account")
	return clients.Account{}
}
