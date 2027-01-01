package workerproto

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// WorkerActivity is an operator-only snapshot for the current capability version.
type WorkerActivity struct {
	Window        string          `json:"window"`
	SlotLimit     int             `json:"slot_limit"`
	BusySlots     int             `json:"busy_slots"`
	FreeSlots     int             `json:"free_slots"`
	Queued        int             `json:"queued"`
	Deferred      int             `json:"deferred"`
	Succeeded     int             `json:"succeeded"`
	Failed        int             `json:"failed"`
	AverageMS     *int64          `json:"average_ms"`
	BucketSeconds int             `json:"bucket_seconds"`
	History       []OutcomeBucket `json:"history"`
}

type OutcomeBucket struct {
	CPUPercent  *float64  `json:"cpu_percent"`
	MemoryBytes *int64    `json:"memory_bytes"`
	Start       time.Time `json:"start"`
	Succeeded   int       `json:"succeeded"`
	Failed      int       `json:"failed"`
}

type SessionRuntime struct {
	OpenedAt time.Time `json:"opened_at"`
	Resources
}

type Resources struct {
	Version       *string  `json:"version"`
	UptimeSeconds *int64   `json:"uptime_seconds"`
	CPUPercent    *float64 `json:"cpu_percent"`
	MemoryBytes   *int64   `json:"memory_bytes"`
}

var versionPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,63}$`)

// Optional telemetry never controls leases or dispatch. Ignore invalid samples
// without interrupting heartbeats from old or third-party protocol clients.
func heartbeatResources(raw json.RawMessage) Resources {
	var ext struct {
		Resources Resources `json:"resources"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &ext) != nil {
		return Resources{}
	}
	r := ext.Resources
	if r.Version != nil && !versionPattern.MatchString(*r.Version) {
		r.Version = nil
	}
	if r.UptimeSeconds != nil && (*r.UptimeSeconds < 0 || *r.UptimeSeconds > 1<<40) {
		r.UptimeSeconds = nil
	}
	if r.MemoryBytes != nil && (*r.MemoryBytes < 0 || *r.MemoryBytes > 1<<53-1) {
		r.MemoryBytes = nil
	}
	if r.CPUPercent != nil && (*r.CPUPercent < 0 || *r.CPUPercent > 100*65536) {
		r.CPUPercent = nil
	}
	return r
}

var ErrActivityWindow = errors.New("expected window=1h, 24h or 7d")

func (r *Repo) ListWorkerActivity(ctx context.Context, window string) ([]WorkerView, error) {
	var buckets, seconds int
	switch window {
	case "1h":
		buckets, seconds = 12, 300
	case "24h":
		buckets, seconds = 24, 3600
	case "7d":
		buckets, seconds = 28, 21600
	default:
		return nil, ErrActivityWindow
	}
	var views []WorkerView
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var now time.Time
		if err := tx.QueryRow(ctx, "SELECT now()").Scan(&now); err != nil {
			return err
		}
		var err error
		views, err = collectWorkers(ctx, tx, nil, true)
		if err != nil {
			return err
		}
		step := time.Duration(seconds) * time.Second
		start := now.UTC().Add(-time.Duration(buckets) * step)
		byID := make(map[string]*WorkerActivity, len(views))
		for _, v := range views {
			a := v.Activity
			a.Window, a.BucketSeconds = window, seconds
			a.History = make([]OutcomeBucket, buckets)
			for i := range a.History {
				a.History[i].Start = start.Add(time.Duration(i) * step)
			}
			byID[v.WorkerID] = a
		}
		if err := readQueue(ctx, tx, byID); err != nil {
			return err
		}
		if err := readOutcomes(ctx, tx, byID, start, seconds); err != nil {
			return err
		}
		return readUsage(ctx, tx, byID, start, seconds)
	})
	if err != nil {
		return nil, fmt.Errorf("read worker activity: %w", err)
	}
	return views, nil
}

func readQueue(ctx context.Context, tx pgx.Tx, byID map[string]*WorkerActivity) error {
	// Count all occupied owner slots, even if a session closed before its
	// final lease expired. A role limit is shared across replicas.
	rows, err := tx.Query(ctx, `
		WITH busy AS (
		    SELECT owner_key, count(*) AS occupied FROM worker_slot_holds
		    WHERE released_at IS NULL GROUP BY owner_key
		), queue AS (
		    SELECT capability_id, capability_version, count(*) AS queued,
		           count(*) FILTER (WHERE queue_paused OR not_before > now()) AS deferred
		    FROM jobs WHERE dispatch_owner='protocol' AND status='queued'
		      AND protocol_deadline > now()
		      AND (workflow_snapshot_id IS NULL OR step_id IS NOT NULL)
		    GROUP BY capability_id, capability_version
		)
		SELECT i.worker_id::text, COALESCE(b.occupied,0), COALESCE(q.queued,0), COALESCE(q.deferred,0)
		FROM worker_identities i
		LEFT JOIN worker_capabilities c ON c.worker_id = i.worker_id
		LEFT JOIN busy b ON b.owner_key = i.worker_id::text
		LEFT JOIN queue q ON q.capability_id = c.id AND q.capability_version = c.version`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var busy, queued, deferred int
		if err := rows.Scan(&id, &busy, &queued, &deferred); err != nil {
			return err
		}
		if a := byID[id]; a != nil {
			a.BusySlots, a.Queued, a.Deferred = busy, queued, deferred
			a.FreeSlots = min(a.FreeSlots, max(0, a.SlotLimit-busy))
		}
	}
	return rows.Err()
}

func readOutcomes(ctx context.Context, tx pgx.Tx, byID map[string]*WorkerActivity, start time.Time, seconds int) error {
	// Only terminal jobs count. A retry or an intermediate workflow step
	// cannot add another conversion. The final capability owns the outcome.
	rows, err := tx.Query(ctx, `
		SELECT c.worker_id::text,
		       floor(extract(epoch FROM (j.finished_at - $1::timestamptz)) / $2::integer)::int,
		       count(*) FILTER (WHERE j.status='done'), count(*) FILTER (WHERE j.status='failed'),
		       count(*) FILTER (WHERE j.status='done' AND j.started_at <= j.finished_at),
		       COALESCE(sum(extract(epoch FROM (j.finished_at - j.started_at))*1000)
		           FILTER (WHERE j.status='done' AND j.started_at <= j.finished_at),0)::float8
		FROM jobs j JOIN worker_capabilities c
		  ON c.id=j.capability_id AND c.version=j.capability_version
		WHERE j.dispatch_owner='protocol' AND j.status IN ('done','failed')
		  AND j.finished_at >= $1 AND j.finished_at < now()
		GROUP BY 1,2`, start, seconds)
	if err != nil {
		return err
	}
	defer rows.Close()
	type total struct {
		ms    float64
		count int
	}
	times := make(map[string]total)
	for rows.Next() {
		var id string
		var bucket, done, failed, timed int
		var ms float64
		if err := rows.Scan(&id, &bucket, &done, &failed, &timed, &ms); err != nil {
			return err
		}
		a := byID[id]
		if a == nil || bucket < 0 || bucket >= len(a.History) {
			return errors.New("invalid worker activity bucket")
		}
		a.Succeeded += done
		a.Failed += failed
		a.History[bucket].Succeeded = done
		a.History[bucket].Failed = failed
		t := times[id]
		times[id] = total{t.ms + ms, t.count + timed}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, t := range times {
		if t.count > 0 {
			avg := int64(math.Round(t.ms / float64(t.count)))
			byID[id].AverageMS = &avg
		}
	}
	return nil
}

// The protocol leader records at most one observation per worker and minute.
// Do not delay assignments or heartbeats when monitoring is unavailable.
func sampleWorkerUsage(ctx context.Context, pool *pgxpool.Pool) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := pool.Exec(ctx, `
		WITH expired AS (
		    SELECT minute,worker_id FROM worker_usage_minutes
		    WHERE minute < now() - interval '168 hours'
		    ORDER BY minute,worker_id LIMIT 1000
		), removed AS (
		    DELETE FROM worker_usage_minutes u USING expired e
		    WHERE u.minute=e.minute AND u.worker_id=e.worker_id
		)
		INSERT INTO worker_usage_minutes(minute,worker_id,cpu_percent,memory_bytes)
		SELECT date_trunc('minute',now()),worker_id,avg(cpu_percent),round(avg(memory_bytes))::bigint
		FROM worker_sessions
		WHERE closed_at IS NULL AND expires_at > now()
		  AND last_heartbeat_at >= now() - interval '30 seconds'
		  AND (cpu_percent IS NOT NULL OR memory_bytes IS NOT NULL)
		GROUP BY worker_id
		ON CONFLICT DO NOTHING`)
	return err
}

func readUsage(ctx context.Context, tx pgx.Tx, byID map[string]*WorkerActivity, start time.Time, seconds int) error {
	rows, err := tx.Query(ctx, `
		SELECT worker_id::text, floor(extract(epoch FROM (minute - $1::timestamptz)) / $2::integer)::int,
		       avg(cpu_percent),round(avg(memory_bytes))::bigint
		FROM worker_usage_minutes WHERE minute >= $1 AND minute < now()
		GROUP BY 1,2`, start, seconds)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var bucket int
		var cpu *float64
		var memory *int64
		if err := rows.Scan(&id, &bucket, &cpu, &memory); err != nil {
			return err
		}
		if a := byID[id]; a != nil && bucket >= 0 && bucket < len(a.History) {
			a.History[bucket].CPUPercent = cpu
			a.History[bucket].MemoryBytes = memory
		}
	}
	return rows.Err()
}
