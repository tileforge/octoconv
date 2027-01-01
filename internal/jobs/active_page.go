package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ActiveJob deliberately excludes filenames, storage paths, options, callbacks
// and result links. A job ID does not confer any job-owner rights.
type ActiveJob struct {
	ID           uuid.UUID  `json:"job_id"`
	Status       string     `json:"status"`
	Operation    string     `json:"operation"`
	Engine       string     `json:"engine"`
	SourceFormat *string    `json:"source_format"`
	TargetFormat *string    `json:"target_format"`
	CreatedAt    time.Time  `json:"created_at"`
	StartedAt    *time.Time `json:"started_at"`
	ProgressPct  *int       `json:"progress_pct"`
	Stage        *string    `json:"stage"`
	StageIndex   *int       `json:"stage_index"`
	StageCount   *int       `json:"stage_count"`
	BytesIn      string     `json:"bytes_in"`
}

type EngineLoad struct {
	Engine string `json:"engine"`
	Queued int64  `json:"queued"`
	Active int64  `json:"active"`
}

type ActiveJobPage struct {
	ClientID   uuid.UUID    `json:"client_id"`
	SnapshotAt time.Time    `json:"snapshot_at"`
	Engines    []EngineLoad `json:"engines"`
	Jobs       []ActiveJob  `json:"jobs"`
	NextCursor *string      `json:"next_cursor"`
}

type ActiveJobFilter struct {
	Status, Engine string
	Limit          int
	After          *Cursor
}

// Bind the existing keyset cursor to this endpoint, client and filters.
// The SQL predicate independently enforces the client's scope on every page.
func (f ActiveJobFilter) Scope(id uuid.UUID) ListFilter {
	return ListFilter{Sort: "oldest", Query: "active-jobs:" + id.String() + ":" + f.Status + ":" + f.Engine}
}

const MaxActivePageSize = 100

// ClientActiveJobs returns nil for a missing client. The unfiltered counters
// and the page see the same snapshot, including during queue transitions.
func (r *Repo) ClientActiveJobs(ctx context.Context, id uuid.UUID, f ActiveJobFilter) (*ActiveJobPage, error) {
	scope := f.Scope(id)
	if id == uuid.Nil || f.Limit < 1 || f.Limit > MaxActivePageSize || (f.After != nil && !f.After.Matches(scope)) {
		return nil, errors.New("invalid active jobs request")
	}
	page := ActiveJobPage{ClientID: id}
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT now() FROM clients WHERE id=$1", id).Scan(&page.SnapshotAt); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT engine,count(*) FILTER (WHERE status='queued'),count(*) FILTER (WHERE status='active')
     FROM jobs WHERE client_id=$1 AND status IN ('queued','active') GROUP BY engine ORDER BY engine`, id)
		if err != nil {
			return err
		}
		page.Engines, err = pgx.CollectRows(rows, pgx.RowToStructByPos[EngineLoad])
		if err != nil {
			return err
		}
		page.Jobs, err = readActivePage(ctx, tx, id, f)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read active jobs: %w", err)
	}
	if len(page.Jobs) > f.Limit {
		page.Jobs = page.Jobs[:f.Limit]
		last := page.Jobs[f.Limit-1]
		token := EncodeCursor(Cursor{Sort: scope.Sort, Query: scope.Query, CreatedAt: last.CreatedAt, ID: last.ID})
		page.NextCursor = &token
	}
	return &page, nil
}
