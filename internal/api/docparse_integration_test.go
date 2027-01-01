//go:build integration

package api

import (
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/notifications"
	"github.com/tileforge/octoconv/internal/workerproto"
	"github.com/tileforge/octoconv/internal/workflow"
)

func TestDocParseSessionReadiness(t *testing.T) {
	ctx := t.Context()
	pool := isolatedAdminPool(t)
	repo := workerproto.NewRepo(pool)
	id := uuid.New()
	raw, err := os.ReadFile("../../cmd/standalone/manifests/manifest-docparse.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.ApproveInitial(ctx, id, raw); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	workflows := workflow.NewStore(pool)
	alerts := notifications.New(pool, nil)
	check := func(ready bool) {
		t.Helper()
		_, ok, err := repo.Lookup(
			ctx,
			"convert",
			"pdf",
			"md",
		)
		if err != nil || ok != ready {
			t.Fatalf("direct %v: %v", ok, err)
		}
		options, err := workflows.Catalog(ctx, map[string]time.Duration{convert.EngineDocument: 0}, false)
		if err != nil || ready && len(options) != 2 || !ready && len(options) != 0 {
			t.Fatalf("workflow %+v: %v", options, err)
		}
		for _, opt := range options {
			if opt.BudgetSeconds != 120 {
				t.Fatalf("step budget %d", opt.BudgetSeconds)
			}
		}
		exec("UPDATE notification_rules SET checked_at=NULL")
		if err = alerts.Scan(ctx, &notificationStorage{}); err != nil {
			t.Fatal(err)
		}
		var offline bool
		err = pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM notification_incidents
    WHERE worker_id=$1 AND kind='offline' AND closed_at IS NULL)`, id).Scan(&offline)
		if err != nil || offline == ready {
			t.Fatalf("offline = %v with ready = %v: %v", offline, ready, err)
		}
	}
	check(false)
	insertListedSession(t, pool, id, "1 minute", "1 second")
	check(false)
	exec(`UPDATE worker_sessions SET manifest_sha256=(SELECT manifest_sha256 FROM worker_identities)`)
	check(true)
	exec(`UPDATE worker_sessions SET manifest_sha256=repeat('a',64)`)
	check(false)
}
