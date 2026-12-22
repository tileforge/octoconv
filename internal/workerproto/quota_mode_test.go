//go:build integration

package workerproto

import (
	"net/http"
	"testing"
)

func TestPullHonorsClientQuotaMode(t *testing.T) {
	for _, tc := range []struct {
		name, mode         string
		override, assigned bool
	}{
		{"observe", "observe", false, true},
		{"enforce", "enforce", false, false},
		{"global override", "enforce", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln := startConfiguredWorkerListener(t, func(h *Handler) { h.jobsRepo.SetQuotaEnforcementDisabled(tc.override) })
			live := ln.hello(t, readPositiveFixture(t, "manifest-image.json"))
			clientID := insertClient(t, ln.pool)
			setMaxConcurrent(t, ln.pool, clientID, 0)
			if _, err := ln.pool.Exec(t.Context(), `UPDATE clients SET enforcement_mode=$2 WHERE id=$1`, clientID, tc.mode); err != nil {
				t.Fatal(err)
			}
			id := insertPullJob(t, ln.pool, pullJob{clientID: &clientID})
			status, resp := pullOnce(t, live, 1)
			if status != http.StatusOK {
				t.Fatalf("pull status %d", status)
			}
			if !tc.assigned {
				assertEmptyPull(t, resp)
				if jobStatusOf(t, ln.pool, id) != "queued" {
					t.Fatal("capped job changed state")
				}
				return
			}
			if got, ok := pullAssignmentID(t, resp); !ok || got != id {
				t.Fatal("non-enforcing cap blocked assignment")
			}
		})
	}
}
