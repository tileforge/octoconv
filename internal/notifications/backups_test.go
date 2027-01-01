package notifications

import (
	"testing"
	"time"
)

func TestBackupConditions(t *testing.T) {
	now := time.Now()
	recent := now.Add(-time.Hour)
	tests := []struct {
		name  string
		state monitorState
		want  string
	}{
		{"fresh", monitorState{seen: now, latest: &recent, hours: 36}, ""},
		{"missing", monitorState{seen: now, hours: 36}, "backup_stale"},
		{"failed", monitorState{seen: now, latest: &recent, failed: true}, "backup_failed"},
		{"stale", monitorState{seen: now, latest: &recent, hours: 1}, "backup_stale"},
		{"offline", monitorState{seen: recent, daily: true, offline: true}, "backup_offline"},
		{"disabled", monitorState{seen: recent}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ""
			for _, c := range backupConditions(now, tc.state) {
				if c.kind == "backup_offline" && c.delay != 2 {
					t.Fatal("expected reconnect grace after a cold snapshot")
				}
				if c.breach && c.threshold > 0 {
					got += c.kind
				}
			}
			if got != tc.want {
				t.Fatalf("active %q, want %q", got, tc.want)
			}
		})
	}
}
