//go:build integration

package api

import (
	"context"
	"github.com/tileforge/octoconv/internal/backups"
	"github.com/tileforge/octoconv/internal/notifications"
	"testing"
	"time"
)

func TestBackupIncidentLifecycle(t *testing.T) {
	ctx := t.Context()
	pool := isolatedAdminPool(t)
	store := notifications.New(pool, nil)
	env := map[string]string{"NOTIFICATION_WEBHOOK_URL": "https://notify.invalid/backup", "NOTIFICATION_WEBHOOK_SECRET": incidentSecret}
	hook, err := notifications.NewWebhook(func(key string) string { return env[key] }, incidentSender(func(context.Context, string, []byte, int64, string) (int, error) {
		t.Fatal("delivery must stay in the local outbox")
		return 0, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	store.SetWebhook(hook)
	snapshot := backups.Snapshot{}
	store.SetBackupMonitor(func() backups.Snapshot { return snapshot })
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	scan := func(want int) {
		t.Helper()
		exec("UPDATE notification_rules SET checked_at=NULL")
		if err := store.Scan(ctx, &notificationStorage{}); err != nil {
			t.Fatal(err)
		}
		var open int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM notification_incidents WHERE source='storage' AND closed_at IS NULL AND version IS NOT NULL`).Scan(&open); err != nil || open != want {
			t.Fatalf("open=%d, want=%d, err=%v", open, want, err)
		}
	}
	scan(0)
	snapshot = backups.Snapshot{Online: true, Policy: backups.Policy{MaxAge: 36}, Failed: true}
	scan(2)
	var engine string
	if err := pool.QueryRow(ctx, `SELECT webhook_pending->0->'body'->>'engine' FROM notification_incidents WHERE kind='backup_failed'`).Scan(&engine); err != nil || engine != "" {
		t.Fatalf("expected no worker engine for a backup, got %q, err=%v", engine, err)
	}
	snapshot.Failed = false
	snapshot.Latest = time.Now().Unix()
	scan(0)
	snapshot.Online = false
	exec("UPDATE standalone_backup_monitor SET seen_at=now()-interval '30 minutes'")
	scan(0)
	exec("UPDATE notification_incidents SET started_at=now()-interval '3 minutes' WHERE kind='backup_offline'")
	scan(1)
	snapshot.Online = true
	scan(0)
}
