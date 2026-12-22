package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ClientUsage keeps finished work and current reservations separate.
// Byte sums are decimal strings so a browser can add them without rounding.
type ClientUsage struct {
	ClientID   uuid.UUID    `json:"client_id"`
	SnapshotAt time.Time    `json:"snapshot_at"`
	DayFrom    string       `json:"day_from"`
	DayTo      string       `json:"day_to"`
	Daily      []DailyUsage `json:"daily"`
	Live       []LiveUsage  `json:"live"`
}

type DailyUsage struct {
	Day         string  `json:"day"`
	Engine      string  `json:"engine"`
	Done        int64   `json:"done"`
	Failed      int64   `json:"failed"`
	Canceled    int64   `json:"canceled"`
	BytesIn     string  `json:"bytes_in"`
	BytesOut    string  `json:"bytes_out"`
	WallSeconds float64 `json:"wall_seconds"`
}

type LiveUsage struct {
	Engine  string `json:"engine"`
	Queued  int64  `json:"queued"`
	Active  int64  `json:"active"`
	BytesIn string `json:"bytes_in"`
}

// ClientUsageReport reads the ledger and the live queue from the same
// snapshot so a concurrent terminal transition cannot omit or double count
// a job. A nil report means the requested client does not exist.
func (r *Repo) ClientUsageReport(ctx context.Context, id uuid.UUID, days int) (*ClientUsage, error) {
	if days < 1 || days > 30 {
		return nil, errors.New("invalid usage window")
	}
	report := ClientUsage{ClientID: id}
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var now time.Time
		if err := tx.QueryRow(ctx, "SELECT now() FROM clients WHERE id=$1", id).Scan(&now); err != nil {
			return err
		}
		report.SnapshotAt = now.UTC()
		report.DayFrom = report.SnapshotAt.AddDate(0, 0, 1-days).Format(time.DateOnly)
		report.DayTo = report.SnapshotAt.Format(time.DateOnly)

		rows, err := tx.Query(ctx, `
   SELECT to_char(day, 'YYYY-MM-DD'), engine,
          COALESCE(sum(job_count) FILTER (WHERE status='done'),0),
          COALESCE(sum(job_count) FILTER (WHERE status='failed'),0),
          COALESCE(sum(job_count) FILTER (WHERE status='canceled'),0),
          sum(bytes_in)::text, sum(bytes_out)::text, sum(wall_seconds)
   FROM client_usage_daily
   WHERE client_id=$1 AND day BETWEEN $2::date AND $3::date
   GROUP BY day, engine ORDER BY day,engine`, id, report.SnapshotAt.AddDate(0, 0, 1-days), report.SnapshotAt)
		if err != nil {
			return err
		}
		report.Daily, err = pgx.CollectRows(rows, pgx.RowToStructByPos[DailyUsage])
		if err != nil {
			return err
		}

		// Count each job once, regardless of how many inputs it has. The admission
		// amount supersedes individual file sizes when explicitly recorded.
		rows, err = tx.Query(ctx, `
   SELECT j.engine,count(*) FILTER (WHERE j.status='queued'),count(*) FILTER (WHERE j.status='active'),
          sum(COALESCE(j.admitted_input_bytes,
              (SELECT sum(i.size_bytes) FROM job_inputs i WHERE i.job_id=j.id),0))::text
   FROM jobs j
   WHERE j.client_id=$1 AND j.status IN ('queued','active')
   GROUP BY j.engine ORDER BY j.engine`, id)
		if err != nil {
			return err
		}
		report.Live, err = pgx.CollectRows(rows, pgx.RowToStructByPos[LiveUsage])
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read usage report: %w", err)
	}
	return &report, nil
}
