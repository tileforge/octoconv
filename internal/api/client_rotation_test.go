//go:build integration

package api

import (
	"strings"
	"testing"

	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/jobs"
)

func TestSystemClientsRotation(t *testing.T) {
	a := setupClientAdmin(t)
	first := a.issue(t, clientPath, "  factory  ")
	second := a.issue(t, clientPath, "warehouse")
	path := clientPath + "/" + first.Client.String()
	key := a.issue(t, path+"/keys", "Office")
	backup := a.issue(t, path+"/keys", "Backup")
	if key.Client != first.Client || key.Name != "Office" || first.Key != "primary" {
		t.Fatal("wrong key owner or label")
	}
	a.call(t, a.token, "POST", path+"/keys", `{"name":"office"}`, 409)
	a.call(t, a.token, "DELETE", clientPath+"/"+second.Client.String()+"/keys/"+key.Key, "", 404)
	a.call(t, a.token, "POST", clientPath+"/"+second.Client.String()+"/keys", `{"name":"Office"}`, 201)
	account := a.account(t, first.Client, key.Secret, backup.Secret, first.Secret)
	if account.Name != "factory" || account.Operator || len(account.Keys) != 3 {
		t.Fatal("wrong account metadata")
	}
	job, err := a.jobs.Create(t.Context(), jobs.CreateParams{ClientID: first.Client, Operation: "convert", Engine: "image", SourceFormat: "png", TargetFormat: "jpg"})
	if err != nil {
		t.Fatal(err)
	}
	url := "/v1/jobs/" + job.String()
	for _, raw := range []string{first.Secret, key.Secret, backup.Secret} {
		a.call(t, raw, "GET", url, "", 200)
	}
	for _, raw := range []string{a.token, second.Secret} {
		a.call(t, raw, "GET", url, "", 404)
		if strings.Contains(a.call(t, raw, "GET", "/v1/jobs", "", 200).Body.String(), job.String()) {
			t.Fatal("cross-client list")
		}
	}
	for range 2 {
		a.call(t, a.token, "DELETE", path+"/keys/"+key.Key, "", 204)
	}
	a.call(t, key.Secret, "GET", url, "", 401)
	next := a.issue(t, path+"/keys", "Office")
	a.call(t, a.token, "PUT", path+"/access", `{"enabled":false}`, 204)
	for _, raw := range []string{first.Secret, backup.Secret, next.Secret} {
		a.call(t, raw, "GET", url, "", 401)
	}
	a.call(t, a.token, "POST", path+"/keys", `{"name":"Hook"}`, 409)
	a.call(t, a.token, "DELETE", path+"/keys/primary", "", 204)
	a.call(t, a.token, "PUT", path+"/access", `{"enabled":true}`, 204)
	for _, raw := range []string{key.Secret, first.Secret} {
		a.call(t, raw, "GET", url, "", 401)
	}
	for _, raw := range []string{backup.Secret, next.Secret} {
		a.call(t, raw, "GET", url, "", 200)
	}
}

func TestSystemClientsLegacySecondary(t *testing.T) {
	a := setupClientAdmin(t)
	c := a.issue(t, clientPath, "cli")
	path := clientPath + "/" + c.Client.String()
	pool := workerAdminPool(t)
	// Reproduce a secondary key that was already present at migration time.
	if _, err := pool.Exec(t.Context(), "UPDATE clients SET api_key_hash_secondary=$1 WHERE id=$2", auth.HashKey(a.salt, "legacy"), c.Client); err != nil {
		t.Fatal(err)
	}
	row := a.account(t, c.Client, "legacy")
	if len(row.Keys) != 2 || row.Keys[1].ID != "secondary" || row.Keys[1].CreatedAt != nil {
		t.Fatal("legacy key metadata")
	}
	a.call(t, "legacy", "GET", "/v1/formats", "", 200)
	a.call(t, a.token, "DELETE", path+"/keys/secondary", "", 204)
	a.call(t, "legacy", "GET", "/v1/formats", "", 401)
	if err := a.repo.AddSecondaryKey(t.Context(), c.Client, auth.HashKey(a.salt, "replacement")); err != nil {
		t.Fatal(err)
	}
	a.call(t, a.token, "DELETE", path+"/keys/secondary", "", 404)
	a.call(t, "replacement", "GET", "/v1/formats", "", 200)
	for _, k := range a.account(t, c.Client, "replacement").Keys {
		if k.Name == "secondary" {
			a.call(t, a.token, "DELETE", path+"/keys/"+k.ID, "", 204)
		}
	}
	a.call(t, "replacement", "GET", "/v1/formats", "", 401)
}
