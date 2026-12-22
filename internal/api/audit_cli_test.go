//go:build integration

package api

import (
	"testing"

	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/auth"
)

func TestAuditCLIKeyRotation(t *testing.T) {
	a := setupClientAdmin(t)
	ctx := audit.CLI(t.Context())
	id, err := a.repo.Create(ctx, "CLI", auth.HashKey(a.salt, fixtureSecret(t)))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.repo.AddSecondaryKey(ctx, id, auth.HashKey(a.salt, fixtureSecret(t))); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.repo.RevokeKey(ctx, id, "secondary"); err != nil {
			t.Fatal(err)
		}
	}
	events := a.events(t, "source=cli&target_id="+id.String()).Events
	if len(events) != 3 || events[0].Details.KeyID == nil || *events[0].Details.KeyID != *events[1].Details.KeyID || events[2].Action != "client.created" {
		t.Fatal("invalid CLI rotation history")
	}
}
