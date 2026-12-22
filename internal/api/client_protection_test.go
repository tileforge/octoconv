//go:build integration

package api

import (
	"testing"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/auth"
)

func fixtureSecret(t *testing.T) string {
	t.Helper()
	secret, err := auth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

func TestSystemClientsLegacySecondary(t *testing.T) {
	a := setupClientAdmin(t)
	pool := workerAdminPool(t)
	legacy, replacement, next := fixtureSecret(t), fixtureSecret(t), fixtureSecret(t)
	var id uuid.UUID
	// Existing rows have no issuance ID or date until the CLI replaces a key.
	err := pool.QueryRow(t.Context(), "INSERT INTO clients(name,api_key_hash_secondary) VALUES('cli',$1) RETURNING id",
		auth.HashKey(a.salt, legacy)).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	path := clientPath + "/" + id.String() + "/keys/"
	row := a.account(t, id, legacy)
	if len(row.Keys) != 1 || row.Keys[0].ID != "secondary" || row.Keys[0].CreatedAt != nil {
		t.Fatal("legacy key metadata")
	}
	a.call(t, legacy, "GET", "/v1/formats", "", 200)
	a.call(t, a.token, "DELETE", path+"secondary", "", 204)
	a.call(t, legacy, "GET", "/v1/formats", "", 401)
	if err := a.repo.AddSecondaryKey(t.Context(), id, auth.HashKey(a.salt, replacement)); err != nil {
		t.Fatal(err)
	}
	a.call(t, a.token, "DELETE", path+"secondary", "", 404)
	a.call(t, replacement, "GET", "/v1/formats", "", 200)
	prior := a.account(t, id, replacement).Keys[0]
	if prior.CreatedAt == nil || prior.ID == "secondary" {
		t.Fatal("missing secondary identity")
	}
	a.call(t, a.token, "DELETE", path+prior.ID, "", 204)
	a.call(t, replacement, "GET", "/v1/formats", "", 401)
	// The previous CLI only updated the hash and revocation timestamp.
	if _, err := pool.Exec(t.Context(), `UPDATE clients SET api_key_hash_secondary=$1,secondary_revoked_at=NULL WHERE id=$2`,
		auth.HashKey(a.salt, next), id); err != nil {
		t.Fatal(err)
	}
	a.call(t, a.token, "DELETE", path+prior.ID, "", 404)
	a.call(t, next, "GET", "/v1/formats", "", 200)
}

func TestSystemClientsReplicaProtection(t *testing.T) {
	a := setupClientAdmin(t)
	ctx := t.Context()
	secret := fixtureSecret(t)
	id, err := a.repo.Create(ctx, "new operator", auth.HashKey(a.salt, secret))
	if err != nil {
		t.Fatal(err)
	}
	protect := func(id uuid.UUID) error { return a.repo.ProtectOperators(ctx, map[uuid.UUID]struct{}{id: {}}) }
	web := a.issue(t, clientPath, "web")
	if protect(web.Client) == nil {
		t.Fatal("promoted a web primary")
	}
	path := clientPath + "/" + id.String()
	named := a.issue(t, path+"/keys", "ERP")
	if protect(id) == nil {
		t.Fatal("promoted an active named key")
	}
	a.call(t, a.token, "DELETE", path+"/keys/"+named.Key, "", 204)
	for range 2 {
		if err := protect(id); err != nil {
			t.Fatal(err)
		}
	}
	// Another replica has now reserved this account. This API has the old
	// allowlist and must neither grant it rights nor change its credentials.
	if !a.account(t, id).Operator {
		t.Fatal("protected operator shown as editable")
	}
	a.call(t, secret, "GET", clientPath, "", 404)
	a.call(t, a.token, "POST", path+"/keys", `{"name":"new"}`, 409)
	a.call(t, a.token, "PUT", path+"/access", `{"enabled":false}`, 409)
	a.call(t, a.token, "DELETE", path+"/keys/primary", "", 409)
	a.call(t, secret, "GET", "/v1/formats", "", 200)
	a.call(t, named.Secret, "GET", "/v1/formats", "", 401)
}
