package diagnostics

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tileforge/octoconv/internal/convert"
)

func TestWorkerReportingOptIn(t *testing.T) {
	for _, tc := range []struct {
		dsn, workers string
		wantErr      bool
	}{
		{"", "true", false},
		{"https://public@example.invalid/1", "", false},
		{"https://public@example.invalid/1", "false", false},
		{"https://public@example.invalid/1", "invalid-secret", true},
	} {
		r, err := New(func(k string) string {
			return map[string]string{"SENTRY_DSN": tc.dsn, "SENTRY_WORKERS_ENABLED": tc.workers}[k]
		})
		if (err != nil) != tc.wantErr || err != nil && strings.Contains(err.Error(), "secret") {
			t.Fatal("invalid configuration handling")
		}
		if r.WorkersEnabled() {
			t.Fatal("worker reporting must be opt-in")
		}
		r.ReportWorker(convert.EngineCAD, "", "offline")
		r.Close()
	}
}

func TestWorkerEnvelope(t *testing.T) {
	events := make(chan []byte, 80)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
		}
		events <- data
	}))
	defer sink.Close()
	r := configure(t, sink.URL, map[string]string{"SENTRY_WORKERS_ENABLED": "true"})
	if !r.WorkersEnabled() || r.UIEnabled() {
		t.Fatal("independent opt-in expected")
	}
	engines := append(convert.AllEngines(), "imagepdf", "custom")
	for _, engine := range engines {
		if engine == "custom" {
			// The notification scanner returns an empty engine for native roles
			// without a legacy mapping. Never export their arbitrary identifiers.
			r.ReportWorker("", "private.customer.first", "offline")
			r.ReportWorker("", "private.customer.second", "offline")
			r.ReportWorker("", "private.customer.first", "lease_expired")
		} else if engine == "imagepdf" {
			r.ReportWorker(convert.EngineImage, "octoconv.convert.imagepdf", "offline")
		} else {
			r.ReportWorker(engine, "private.customer.capability", "offline")
		}
	}
	for _, reason := range []string{"sandbox_unavailable", "assignment_rejected", "lease_expired", "timeout_exhausted", "transfer_failed"} {
		r.ReportWorker(convert.EngineCAD, "private.customer.capability", reason)
	}
	r.ReportWorker("private.engine", "", "lease_expired")
	r.ReportWorker(convert.EngineCAD, "", "private.message")
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() { r.ReportWorker(convert.EngineArchive, "", "lease_expired") })
	}
	wg.Wait()
	r.Close()
	if len(events) != len(engines)+6 {
		t.Fatalf("got %d events", len(events))
	}
	seen := map[string]bool{}
	for len(events) > 0 {
		raw := string(<-events)
		if strings.Contains(raw, "private") || strings.Contains(raw, "capability_id") {
			t.Fatal("raw label in envelope")
		}
		lines := strings.Split(strings.TrimSpace(raw), "\n")
		if len(lines) != 3 {
			t.Fatal("invalid envelope")
		}
		var event struct {
			Tags        map[string]string
			Fingerprint []string
			Level       string
		}
		if err := json.Unmarshal([]byte(lines[2]), &event); err != nil {
			t.Fatal(err)
		}
		engine, reason := event.Tags["engine"], event.Tags["reason"]
		if event.Level != "error" || event.Tags["component"] != "worker" || !slices.Contains(engines, engine) ||
			!slices.Equal(event.Fingerprint, []string{"worker", engine, reason}) || seen[engine+"/"+reason] {
			t.Fatal("unexpected identity or grouping")
		}
		seen[engine+"/"+reason] = true
	}
	for _, engine := range engines {
		if !seen[engine+"/offline"] {
			t.Errorf("missing %s", engine)
		}
	}
}

func TestWorkerRateWindow(t *testing.T) {
	w := workerReports{last: make(map[string]time.Time)}
	start := time.Now()
	if !w.allow("a", start) || w.allow("a", start.Add(59*time.Second)) || !w.allow("a", start.Add(time.Minute)) {
		t.Fatal("fixed one-minute cooldown required")
	}
}
