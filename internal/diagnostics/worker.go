package diagnostics

import (
	"sync"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/tileforge/octoconv/internal/convert"
)

// Worker incidents share Core's bounded transport. The set of possible keys is
// bounded by the engine registry and the fixed list of conditions below.
type workerReports struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (w *workerReports) allow(key string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if previous, ok := w.last[key]; ok && now.Sub(previous) < time.Minute {
		return false
	}
	w.last[key] = now
	return true
}

func (r *Reporter) WorkersEnabled() bool { return r != nil && r.workers != nil }

// ReportWorker uses only fixed engine and reason labels. The capability
// stays local, even for custom roles. There is no message or payload argument.
func (r *Reporter) ReportWorker(engine, capability, reason string) {
	if !r.WorkersEnabled() {
		return
	}
	switch {
	case engine == convert.EngineDocument && capability == "octoconv.convert.docparse":
		engine = "docparse"
	case engine == convert.EngineImage && capability == "octoconv.convert.imagepdf":
		engine = "imagepdf"
	case reason == "offline" && engine == "" && capability != "":
		// The inbox also monitors roles without a legacy engine mapping.
		engine = "custom"
	case !convert.IsKnownEngine(engine):
		return
	}
	var description string
	switch reason {
	case "assignment_rejected":
		description = "Worker rejected the assignment or capability"
	case "sandbox_unavailable":
		description = "Worker could not establish its sandbox"
	case "transfer_failed":
		description = "Worker reported a transfer or upstream error"
	case "timeout_exhausted":
		description = "Worker timed out and no retry remained"
	case "lease_expired":
		description = "An active worker lease expired before the attempt deadline"
	case "offline":
		description = "No ready replica remained for the configured interval"
	default:
		return
	}
	if !r.workers.allow(engine+"/"+reason, time.Now()) {
		return
	}
	r.send(&sentry.Event{
		Platform: "other", Level: sentry.LevelError,
		Tags:        map[string]string{"component": "worker", "engine": engine, "reason": reason},
		Fingerprint: []string{"worker", engine, reason},
		Exception:   []sentry.Exception{{Type: "Worker " + engine, Value: description}},
	})
}
