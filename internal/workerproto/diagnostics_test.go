package workerproto

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/jobs"
)

func TestWorkerFailureClassification(t *testing.T) {
	for _, marker := range []string{"input", "output"} {
		if failureReason(ImagePDFCapability, "engine_error", marker) != "transfer_failed" || failureReason("octoconv.convert.image", "engine_error", marker) != "" {
			t.Fatal("transfer marker must be specific to the image-PDF worker")
		}
	}
	for _, tc := range []struct{ code, message, want string }{
		{"engine_error", "assignment", "assignment_rejected"},
		{"engine_error", "capability", "assignment_rejected"},
		{"engine_error", "origin_rejected", "transfer_failed"},
		{"engine_error", "status 503", "transfer_failed"},
		{"engine_error", "engine sandbox could not be established", "sandbox_unavailable"},
		{"engine_error", "user.stl: assignment", ""},
		{"engine_error", "invalid zip file", ""},
		{"engine_error", "output too large", ""},
		{"engine_error", "status 503?sig=secret", ""},
		{"engine_error", "convert", ""},
		{"untrusted", "assignment", ""},
		{"reconciler_exhausted", "status 500", ""},
		{"cad_unreadable", "assignment", ""},
		{"invalid_options", "status 503", ""},
	} {
		if got := failureReason("", tc.code, tc.message); got != tc.want {
			t.Errorf("classify %q %q = %q, want %q", tc.code, tc.message, got, tc.want)
		}
	}
}

// The POSTs run through the real mTLS handler. The transaction must commit
// before observers run, including when a failed timeout consumes the last try.
func TestWorkerReportsCommittedFailure(t *testing.T) {
	reports := make(chan string, 12)
	listener := startConfiguredWorkerListener(t, func(h *Handler) {
		h.SetWorkerObserver(func(engine, capability, reason string) {
			reports <- engine + "/" + capability + "/" + reason
		})
	})
	live := listener.hello(t, readPositiveFixture(t, "manifest-image.json"))
	restoreJitter(t)
	for _, reason := range []string{"terminate", "lease_lost", "cancel"} {
		token, attempt, _ := insertActiveAttempt(t, live, 60, 120)
		status, _, _ := postAttempt(t, live, attemptPaths(live.addr, attempt)[4], token, []byte(fmt.Sprintf(`{"protocol_version":2,"reason":%q}`, reason)))
		if status != http.StatusOK || len(reports) != 0 {
			t.Fatalf("stopped %s: status %d, reports %d", reason, status, len(reports))
		}
	}
	for _, tc := range []struct {
		code, message, want, status string
		exhaust                     bool
	}{
		{"engine_error", "assignment", "assignment_rejected", "failed", false},
		{"nope", "assignment", "", "failed", false},
		{"engine_error", "corrupt file.pdf", "", "failed", false},
		{"invalid_options", "assignment", "", "failed", false},
		{"timeout", "private URL", "", "queued", false},
		{"timeout", "private URL", "timeout_exhausted", "failed", true},
	} {
		token, attempt, job := insertActiveAttempt(t, live, 60, 120)
		if tc.exhaust {
			exhaustWorkerBudget(t, live, job)
		}
		path := attemptPaths(live.addr, attempt)[2]
		body := []byte(fmt.Sprintf(`{"protocol_version":2,"engine_code":%q,"message":%q}`, tc.code, tc.message))
		status, _, _ := postAttempt(t, live, path, token, body)
		if status != http.StatusOK || jobStatusOf(t, live.pool, job) != tc.status {
			t.Fatalf("%s: status %d, job %s", tc.code, status, jobStatusOf(t, live.pool, job))
		}
		status, _, _ = postAttempt(t, live, path, token, body)
		if status != http.StatusConflict {
			t.Fatal("duplicate failure accepted")
		}
		if tc.want != "" {
			select {
			case got := <-reports:
				if got != "image/octoconv.convert.image/"+tc.want {
					t.Fatalf("unexpected report %q", got)
				}
			default:
				t.Fatalf("missing %s", tc.want)
			}
		}
		if len(reports) != 0 {
			t.Fatalf("unexpected or duplicate event for %s", tc.code)
		}
	}
}

func exhaustWorkerBudget(t *testing.T, live liveSession, job uuid.UUID) {
	t.Helper()
	var step uuid.UUID
	if err := live.pool.QueryRow(t.Context(), `SELECT step_id FROM jobs WHERE id=$1`, job).Scan(&step); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		insertSlotHold(t, live.pool, slotHold{owner: uuid.New().String(), sessionID: uuid.New(), jobID: &job, stepID: &step, state: "failed", released: true})
	}
}

func TestWorkerReportSkippedOnRollback(t *testing.T) {
	live := openHello(t)
	_, hold, job := insertActiveAttempt(t, live, -1, 120)
	original := attemptJitter
	t.Cleanup(func() { attemptJitter = original })
	failure := errors.New("simulated backoff failure")
	attemptJitter = func(int) (int, error) { return 0, failure }
	err := releaseOneLease(t.Context(), live.pool, jobs.NewRepo(live.pool), hold, job, func(string, string, string) { t.Error("reported rolled back release") })
	if !errors.Is(err, failure) || holdState(t, live.pool, hold) != "active" {
		t.Fatalf("expected rollback, got %v", err)
	}
}

func TestWorkerReportsExpiredLease(t *testing.T) {
	live := openHello(t)
	ctx := t.Context()
	repo := jobs.NewRepo(live.pool)
	restoreJitter(t)
	for _, tc := range []struct {
		name     string
		deadline int
		exhaust  bool
		want     string
	}{
		{"lost", 120, false, "lease_expired"},
		{"deadline", -1, false, ""},
		{"exhausted", -1, true, "timeout_exhausted"},
		{"draining", 120, false, ""},
		{"paused", 120, false, ""},
		{"closed", 120, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, hold, job := insertActiveAttempt(t, live, -1, tc.deadline)
			if tc.exhaust {
				exhaustWorkerBudget(t, live, job)
			}
			if _, err := live.pool.Exec(ctx, `UPDATE worker_sessions SET
     drain_at=CASE WHEN $2='draining' THEN now() END,
     closed_at=CASE WHEN $2='closed' THEN now() END WHERE id=$1`, live.sessionID, tc.name); err != nil {
				t.Fatal(err)
			}
			if _, err := live.pool.Exec(ctx, `UPDATE worker_identities SET operator_paused=$2 WHERE worker_id=$1`, live.workerID, tc.name == "paused"); err != nil {
				t.Fatal(err)
			}
			got := ""
			observe := func(engine, capability, reason string) {
				if engine != "image" || capability != "octoconv.convert.image" || holdState(t, live.pool, hold) != "failed" {
					t.Fatal("wrong identity or uncommitted lease")
				}
				got += reason
			}
			for range 2 {
				if err := releaseOneLease(ctx, live.pool, repo, hold, job, observe); err != nil {
					t.Fatal(err)
				}
			}
			if got != tc.want {
				t.Fatalf("reported %q, want %q", got, tc.want)
			}
		})
	}
}
