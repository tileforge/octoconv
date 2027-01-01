package workerproto

import (
	"net/http"
	"testing"
)

func TestOptionalWorkerResources(t *testing.T) {
	live := openHello(t)
	repo := NewRepo(live.pool)
	send := func(body string) Resources {
		t.Helper()
		status, _, _ := doJSON(t, live.client, http.MethodPost, live.sessionURL()+"/heartbeat", live.token, []byte(body), nil)
		if status != http.StatusOK {
			t.Fatalf("heartbeat: %d", status)
		}
		views, err := repo.ListWorkerActivity(t.Context(), "1h")
		if err != nil {
			t.Fatal(err)
		}
		s, ok := findSession(views, live.sessionID)
		if !ok || s.Runtime == nil {
			t.Fatal("missing session")
		}
		return s.Runtime.Resources
	}
	current := send(`{"protocol_version":2,"extensions":{"resources":{"version":"v1.2.3","cpu_percent":154.2,"uptime_seconds":30,"memory_bytes":0}}}`)
	if current.Version == nil || *current.Version != "v1.2.3" || current.CPUPercent == nil || *current.CPUPercent != 154.2 || current.UptimeSeconds == nil || *current.UptimeSeconds != 30 || current.MemoryBytes == nil || *current.MemoryBytes != 0 {
		t.Fatalf("unexpected sample %+v", current)
	}
	for _, body := range []string{
		`{"protocol_version":2}`,
		`{"protocol_version":2,"extensions":{"resources":["bad"]}}`,
		`{"protocol_version":2,"extensions":{"resources":{"version":"hidden\ninput","cpu_percent":-1,"uptime_seconds":-1,"memory_bytes":-5}}}`,
	} {
		if got := send(body); got != (Resources{}) {
			t.Fatalf("stale or invalid sample %+v", got)
		}
	}
}

func TestWorkerResourceHistory(t *testing.T) {
	live := openHello(t)
	pool := live.pool
	ctx := t.Context()
	repo := NewRepo(pool)
	if _, err := pool.Exec(ctx, `INSERT INTO worker_usage_minutes(minute,worker_id,cpu_percent)
	    VALUES (now()-interval '8 days',$1,900)`, live.workerID); err != nil {
		t.Fatal(err)
	}
	cpu, mem := 42.75, int64(123456)
	if _, err := repo.touchHeartbeat(ctx, live.sessionID, Resources{CPUPercent: &cpu, MemoryBytes: &mem}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := sampleWorkerUsage(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	var duplicates int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM worker_usage_minutes WHERE worker_id=$1
            AND (minute<now()-interval '168 hours' OR cpu_percent<>42.75)`, live.workerID).Scan(&duplicates); err != nil || duplicates != 0 {
		t.Fatalf("unexpected rows %d, err=%v", duplicates, err)
	}
	for _, window := range []string{"1h", "24h", "7d"} {
		views, err := repo.ListWorkerActivity(ctx, window)
		if err != nil {
			t.Fatal(err)
		}
		series := findWorker(views, live.workerID).Activity.History
		last := series[len(series)-1]
		if series[0].CPUPercent != nil || last.CPUPercent == nil || *last.CPUPercent != cpu || last.MemoryBytes == nil || *last.MemoryBytes != mem {
			t.Fatalf("%s: %+v", window, last)
		}
	}
}
