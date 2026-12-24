//go:build integration

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tileforge/octoconv/internal/notifications"
	"github.com/tileforge/octoconv/internal/webhook"
)

type incidentSender func(context.Context, string, []byte, int64, string) (int, error)

func (f incidentSender) Deliver(ctx context.Context, url string, body []byte, stamp int64, signature string) (int, error) {
	return f(ctx, url, body, stamp, signature)
}

const incidentSecret = "only-for-incident-signature-tests"

// A closed incident can overwrite the inbox version while its original
// opening is still retrying. The two snapshots must remain independently
// deliverable in order across process restarts.
func TestNotificationWebhookLifecycle(t *testing.T) {
	ctx := t.Context()
	pool := isolatedAdminPool(t)
	id, capability := insertListedWorker(t, pool)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	var store *notifications.Store
	var bodies []string
	sender := incidentSender(func(_ context.Context, url string, body []byte, stamp int64, sig string) (int, error) {
		if url != "https://notify.invalid/first" || sig != webhook.SignPayload([]byte(incidentSecret), stamp, body) {
			t.Fatal("unexpected destination or signature")
		}
		for _, secret := range []string{capability, id.String(), incidentSecret, "notify.invalid", "secret-bucket", "customer"} {
			if strings.Contains(string(body), secret) {
				t.Fatal("unexpected data in delivery")
			}
		}
		bodies = append(bodies, string(body))
		if len(bodies) == 1 {
			return 503, errors.New("private delivery failure")
		}
		return http.StatusNoContent, nil
	})
	configure := func(endpoint string) {
		store = notifications.New(pool, nil)
		if endpoint == "" {
			return
		}
		env := map[string]string{"NOTIFICATION_WEBHOOK_URL": "https://notify.invalid/" + endpoint, "NOTIFICATION_WEBHOOK_SECRET": incidentSecret}
		hook, err := notifications.NewWebhook(func(k string) string { return env[k] }, sender)
		if err != nil {
			t.Fatal(err)
		}
		store.SetWebhook(hook)
	}
	scan := func() {
		t.Helper()
		exec(`UPDATE notification_rules SET checked_at=NULL`)
		if err := store.Scan(ctx, &notificationStorage{}); err != nil {
			t.Fatal(err)
		}
	}
	deliver := func(want bool) {
		t.Helper()
		got, err := store.DeliverNext(ctx)
		if got != want || err != nil {
			t.Fatalf("delivery=%v, want %v, err=%v", got, want, err)
		}
	}
	configure("first")
	scan()
	deliver(false)
	exec(`UPDATE notification_incidents SET started_at=now()-interval '2 minutes'`)
	// An unavailable delivery table must not block opening the incident,
	// notifying the offline observer or later closing the same incident.
	opened := 0
	store.SetOfflineObserver(func(string, string) { opened++ })
	exec(`ALTER TABLE notification_outbox ADD CONSTRAINT reject_enqueue CHECK(false)`)
	scan()
	if sent, err := store.DeliverNext(ctx); err == nil || sent || opened != 1 {
		t.Fatal("queue failure did not preserve offline alert")
	}
	exec(`UPDATE worker_identities SET operator_paused=true WHERE worker_id=$1`, id)
	scan()
	var closed bool
	if err := pool.QueryRow(ctx, `SELECT closed_at IS NOT NULL AND jsonb_array_length(webhook_pending)=2 FROM notification_incidents WHERE worker_id=$1`, id).Scan(&closed); err != nil || !closed || opened != 1 {
		t.Fatal("missing committed lifecycle during queue outage")
	}
	exec(`ALTER TABLE notification_outbox DROP CONSTRAINT reject_enqueue`)
	scan()
	deliver(true)
	deliver(false)
	// No transport runs while disabled, nor may another destination inherit
	// pending traffic when an administrator changes the URL.
	exec(`UPDATE notification_outbox SET due_at=now()-interval '1 second'`)
	configure("")
	deliver(false)
	configure("other")
	deliver(false)
	configure("first")
	deliver(true)
	deliver(true)
	scan()
	deliver(false)
	if len(bodies) != 3 || bodies[0] != bodies[1] {
		t.Fatal("unstable retry payload or duplicate delivery")
	}
	var open, close map[string]any
	if json.Unmarshal([]byte(bodies[0]), &open) != nil || json.Unmarshal([]byte(bodies[2]), &close) != nil {
		t.Fatal("invalid payload")
	}
	if open["event"] != "incident.opened" || open["engine"] != "image" || open["kind"] != "offline" || open["reason"] != "" ||
		close["event"] != "incident.closed" || close["reason"] != "inactive" || close["incident_id"] != open["incident_id"] || close["version"] == open["version"] {
		t.Fatal("wrong lifecycle")
	}
	if open["event_id"] == nil || close["event_id"] == nil || open["event_id"] == close["event_id"] {
		t.Fatal("missing unique event identities")
	}
	// Simulate restoring an open incident and its previous sequence position.
	// The same version may be reissued for a different subsequent closure.
	exec(`UPDATE notification_incidents SET closed_at=NULL,reason='',version=$1::text::bigint WHERE worker_id=$2`, open["version"], id)
	exec(`SELECT setval('notification_version',$1::text::bigint,false)`, close["version"])
	exec(`UPDATE notification_rules SET offline_minutes=0`)
	exec(`UPDATE worker_identities SET operator_paused=false WHERE worker_id=$1`, id)
	scan()
	deliver(true)
	var restored map[string]any
	if len(bodies) != 4 || json.Unmarshal([]byte(bodies[3]), &restored) != nil || restored["version"] != close["version"] || restored["incident_id"] != close["incident_id"] || restored["event_id"] == close["event_id"] || restored["reason"] != "rule" {
		t.Fatal("new closure reused the pre-restore event identity")
	}

}

func TestNotificationWebhookFencingAndExpiry(t *testing.T) {
	ctx := t.Context()
	pool := isolatedAdminPool(t)
	store := notifications.New(pool, nil)
	bucket := &notificationStorage{down: true}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	// Opening before opt-in must not send historical incidents.
	scan := func() {
		t.Helper()
		exec(`UPDATE notification_rules SET checked_at=NULL`)
		if err := store.Scan(ctx, bucket); err != nil {
			t.Fatal(err)
		}
	}
	scan()
	exec(`UPDATE notification_incidents SET started_at=now()-interval '2 minutes'`)
	scan()
	calls := 0
	sender := incidentSender(func(_ context.Context, _ string, body []byte, _ int64, _ string) (int, error) {
		calls++
		if !strings.Contains(string(body), "storage") || strings.Contains(string(body), "hidden") {
			t.Error("storage diagnostic leaked")
		}
		if calls == 1 {
			if busy, err := store.DeliverNext(ctx); busy || err != nil {
				t.Fatal("overlapping claim")
			}
			exec(`UPDATE notification_outbox SET due_at=now()`)
			if ok, err := store.DeliverNext(ctx); !ok || err != nil {
				t.Fatal("failed to reclaim abandoned lease")
			}
			return 200, nil // stale ACK cannot erase the newer attempt
		}
		return 500, errors.New("unavailable")
	})
	env := map[string]string{"NOTIFICATION_WEBHOOK_URL": "https://notify.invalid/events", "NOTIFICATION_WEBHOOK_SECRET": incidentSecret}
	hook, err := notifications.NewWebhook(func(k string) string { return env[k] }, sender)
	if err != nil {
		t.Fatal(err)
	}
	store.SetWebhook(hook)
	scan()
	if ready, err := store.DeliverNext(ctx); ready || err != nil {
		t.Fatal("unexpected replay")
	}
	bucket.down = false
	scan()
	for _, seconds := range []int{60, 300, 900, 0} {
		exec(`UPDATE notification_outbox SET due_at=now()`)
		ok, err := store.DeliverNext(ctx)
		var exhausted *notifications.DeliveryExhausted
		if !ok || seconds != 0 && err != nil || seconds == 0 && (!errors.As(err, &exhausted) || exhausted.Status != 500) {
			t.Fatalf("unexpected delivery result: %v", err)
		}
		if seconds != 0 {
			var delay float64
			if err := pool.QueryRow(ctx, `SELECT extract(epoch FROM due_at-now())::float8 FROM notification_outbox`).Scan(&delay); err != nil || delay < float64(seconds)-5 || delay > float64(seconds) {
				t.Fatalf("delay=%v %v", delay, err)
			}
		}
	}
	if ready, err := store.DeliverNext(ctx); ready || err != nil || calls != 5 {
		t.Fatal("unbounded retry")
	}
	bucket.down = true
	scan()
	exec(`UPDATE notification_incidents SET started_at=now()-interval '2 minutes' WHERE closed_at IS NULL`)
	scan()
	if ok, err := store.DeliverNext(ctx); !ok || err != nil {
		t.Fatal("missing delivery for expiry test")
	}
	exec(`UPDATE notification_outbox SET expires_at=now()-interval '1 second'`)
	if ready, err := store.DeliverNext(ctx); ready || err != nil {
		t.Fatal("expired event replayed")
	}
	if err := store.Expire(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notification_outbox`).Scan(&n); err != nil || n != 0 {
		t.Fatal("outbox did not drain")
	}
}

func TestNotificationWebhookConcurrentClaim(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool := isolatedAdminPool(t)
	other, err := pgxpool.NewWithConfig(ctx, pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	first := notifications.New(pool, nil)
	second := notifications.New(other, nil)
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	sender := incidentSender(func(ctx context.Context, _ string, _ []byte, _ int64, _ string) (int, error) {
		started <- struct{}{}
		select {
		case <-release:
			return 204, nil
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	})
	env := map[string]string{"NOTIFICATION_WEBHOOK_URL": "https://notify.invalid/events", "NOTIFICATION_WEBHOOK_SECRET": incidentSecret}
	hook, err := notifications.NewWebhook(func(k string) string { return env[k] }, sender)
	if err != nil {
		t.Fatal(err)
	}
	first.SetWebhook(hook)
	second.SetWebhook(hook)
	bucket := &notificationStorage{down: true}
	if err = first.Scan(ctx, bucket); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `UPDATE notification_incidents SET started_at=now()-interval '2 minutes';
 UPDATE notification_rules SET checked_at=NULL`); err != nil {
		t.Fatal(err)
	}
	if err = first.Scan(ctx, bucket); err != nil {
		t.Fatal(err)
	}
	// Stage the due event without claiming it using a different destination.
	env["NOTIFICATION_WEBHOOK_URL"] = "https://notify.invalid/other"
	otherHook, err := notifications.NewWebhook(func(k string) string { return env[k] }, sender)
	if err != nil {
		t.Fatal(err)
	}
	staging := notifications.New(pool, nil)
	staging.SetWebhook(otherHook)
	if ok, err := staging.DeliverNext(ctx); ok || err != nil {
		t.Fatalf("unexpected staging result: %v", err)
	}
	type result struct {
		sent bool
		err  error
	}
	done := make(chan result, 2)
	start := make(chan struct{})
	for _, store := range []*notifications.Store{first, second} {
		go func() {
			<-start
			ok, err := store.DeliverNext(ctx)
			done <- result{ok, err}
		}()
	}
	close(start)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("no sender")
	}
	select {
	case <-started:
		close(release)
		t.Fatal("two simultaneous sends for one event")
	case r := <-done:
		close(release)
		if r.sent || r.err != nil {
			t.Fatal("expected one idle dispatcher")
		}
	case <-ctx.Done():
		t.Fatal("claim remained locked during HTTP")
	}
	if r := <-done; !r.sent || r.err != nil {
		t.Fatalf("missing successful delivery: %v", r.err)
	}
}
