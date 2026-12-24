//go:build integration

package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tileforge/octoconv/internal/diagnostics"
	"github.com/tileforge/octoconv/internal/notifications"
)

func TestDiagnosticsCustomOffline(t *testing.T) {
	ctx := t.Context()
	pool := isolatedAdminPool(t)
	id, capability := insertListedWorker(t, pool)
	if _, err := pool.Exec(ctx, `UPDATE worker_capabilities SET legacy_engine=NULL, legacy_operation=NULL WHERE worker_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	events := make(chan string, 4)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		data, _ := io.ReadAll(req.Body)
		events <- string(data)
	}))
	defer sink.Close()
	env := map[string]string{
		"SENTRY_DSN":             strings.Replace(sink.URL, "http://", "http://public@", 1) + "/1",
		"SENTRY_WORKERS_ENABLED": "true",
	}
	reporter, err := diagnostics.New(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	inbox := notifications.New(pool, nil)
	inbox.SetOfflineObserver(func(engine, cap string) { reporter.ReportWorker(engine, cap, "offline") })
	scan := func() {
		t.Helper()
		if err := inbox.Scan(ctx, &notificationStorage{}); err != nil {
			t.Fatal(err)
		}
	}
	scan()
	if _, err := pool.Exec(ctx, `UPDATE notification_incidents SET started_at=now()-interval '2 minutes';
 UPDATE notification_rules SET checked_at=NULL`); err != nil {
		t.Fatal(err)
	}
	scan()
	reporter.Close()
	if len(events) != 1 {
		t.Fatalf("got %d reports", len(events))
	}
	raw := <-events
	if !strings.Contains(raw, `"engine":"custom"`) || !strings.Contains(raw, `"reason":"offline"`) ||
		strings.Contains(raw, capability) || strings.Contains(raw, id.String()) {
		t.Fatal("unexpected custom role envelope")
	}
}

func TestDiagnosticsUI(t *testing.T) {
	const path = "/v1/diagnostics/ui"
	const header = "X-Octoconv-Diagnostics"
	const body = `{"kind":"error","name":"TypeError","view":"jobs","bundle":"index","line":42,"column":0}`
	events := make(chan string, 32)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		events <- string(data)
	}))
	defer sink.Close()

	for _, mode := range []string{"disabled", "core", "ui"} {
		t.Run(mode, func(t *testing.T) {
			env := map[string]string{"SENTRY_TRACES_SAMPLE_RATE": "0"}
			if mode != "disabled" {
				env["SENTRY_DSN"] = strings.Replace(sink.URL, "http://", "http://public@", 1) + "/1"
			}
			if mode == "ui" {
				env["SENTRY_UI_ENABLED"] = "true"
			}
			reporter, err := diagnostics.New(func(k string) string { return env[k] })
			if err != nil {
				t.Fatal(err)
			}
			s := newWorkerAdminServer(nil)
			s.SetDiagnostics(reporter)
			s.ipRateRPM, s.clientRateRPM = 20, 10
			if mode != "ui" {
				s.ipRateRPM = 3
			}
			a := adminFixture{Handler: s.Routes(), token: testClientKey}
			a.call(t, "", "POST", path, body, 401)
			flag := a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(header)
			if mode != "ui" {
				if flag != "" {
					t.Fatal("advertised when disabled")
				}
				a.call(t, a.token, "POST", path, body, 404)
				a.call(t, a.token, "GET", "/v1/formats", "", 429)
				reporter.Close()
				if len(events) != 0 {
					t.Fatal("disabled endpoint emitted an event")
				}
				return
			}
			if flag != "v1" {
				t.Fatal("missing discovery header")
			}
			for _, bad := range []string{`{}`, `{"message":"secret",` + body[1:], `{"kind":"error",` + body[1:], body + "{}", strings.Repeat(" ", 8192) + body} {
				a.call(t, a.token, "POST", path, bad, 400)
			}
			for _, bad := range []string{strings.Replace(body, "TypeError", "secret", 1), strings.Replace(body, "42", "10000001", 1), strings.Replace(body, ":0", ":null", 1)} {
				a.call(t, a.token, "POST", path, bad, 422)
			}
			for range 2 {
				a.call(t, a.token, "POST", path, body, 204)
			}
			a.call(t, a.token, "POST", path, body, 429)
			// Twelve report attempts so far. Exhaust the proxy-IP bucket too.
			for range 8 {
				a.call(t, "", "POST", path, body, 401)
			}
			a.call(t, "", "POST", path, body, 429)
			// Normal API traffic has used only one of its ten client slots.
			for range 9 {
				a.call(t, a.token, "GET", "/v1/formats", "", 200)
			}
			a.call(t, a.token, "GET", "/v1/formats", "", 429)
			reporter.Close()
			if len(events) != 2 {
				t.Fatalf("got %d events", len(events))
			}
			for range 2 {
				raw := <-events
				if strings.Contains(raw, testClientKey) || strings.Contains(raw, "secret") || !strings.Contains(raw, "TypeError") || !strings.Contains(raw, "javascript") {
					t.Fatal("unexpected UI envelope")
				}
			}
		})
	}
}
