package jobs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tileforge/octoconv/internal/audit"
)

// Only the protocol scheduler can honor these controls. Never reinterpret
// the state of an old job owned by a legacy queue.
const visibleQueue = `j.dispatch_owner='protocol' AND j.status='queued'
    AND j.protocol_deadline>now() AND (j.workflow_snapshot_id IS NULL OR j.step_id IS NOT NULL)`

type QueueJob struct {
	ID         uuid.UUID  `json:"job_id"`
	ClientID   *uuid.UUID `json:"client_id"`
	ClientName string     `json:"client_name"`
	Operation  string     `json:"operation"`
	Engine     string     `json:"engine"`
	Source     *string    `json:"source_format"`
	Target     *string    `json:"target_format"`
	CreatedAt  time.Time  `json:"created_at"`
	Deadline   time.Time  `json:"deadline"`
	NotBefore  *time.Time `json:"not_before"`
	State      string     `json:"state"`
	Priority   int        `json:"priority"`
	Revision   string     `json:"revision"`
}

type QueuePage struct {
	SnapshotAt time.Time  `json:"snapshot_at"`
	Waiting    int64      `json:"waiting"`
	Delayed    int64      `json:"delayed"`
	Paused     int64      `json:"paused"`
	Jobs       []QueueJob `json:"jobs"`
	Next       *string    `json:"next_cursor"`
}

type QueueFilter struct {
	Engine, State, Search string
	Priority              *int
	Limit                 int
	Cursor                string
}

var ErrQueueCursor = errors.New("invalid queue cursor")

func (f QueueFilter) scope(priority int) string {
	level := "all"
	if f.Priority != nil {
		level = strconv.Itoa(*f.Priority)
	}
	return fmt.Sprintf("queue:%s:%s:%s:%d:%s", f.Engine, f.State, level, priority, f.Search)
}

func (f QueueFilter) position() (any, any, any, error) {
	if f.Cursor == "" {
		return nil, nil, nil, nil
	}
	after, err := DecodeCursor(f.Cursor)
	if err == nil && after.Sort == "oldest" && after.ID != uuid.Nil {
		for priority := -1; priority <= 1; priority++ {
			if after.Query == f.scope(priority) {
				return priority, after.CreatedAt, after.ID, nil
			}
		}
	}
	return nil, nil, nil, ErrQueueCursor
}

const queueMatch = ` FROM jobs j LEFT JOIN clients c ON c.id=j.client_id
    WHERE ` + visibleQueue + `
    AND ($1::text='' OR j.engine=$1)
    AND ($2::int IS NULL OR j.priority=$2)
    AND ($3::text='' OR strpos(lower(c.name),lower($3))>0
        OR starts_with(j.id::text,lower($3)) OR starts_with(j.client_id::text,lower($3)))`

// The counters cover all pages and states for this engine, search and priority.
// No file name, storage key, callback or user-supplied options cross the client boundary.
func (r *Repo) Queue(ctx context.Context, f QueueFilter) (QueuePage, error) {
	var page QueuePage
	if f.Limit < 1 || f.Limit > MaxActivePageSize {
		return page, errors.New("invalid queue limit")
	}
	level, created, id, err := f.position()
	if err != nil {
		return page, err
	}
	err = pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT now(),
            count(*) FILTER (WHERE NOT j.queue_paused AND (j.not_before IS NULL OR j.not_before<=now())),
            count(*) FILTER (WHERE NOT j.queue_paused AND j.not_before>now()),
            count(*) FILTER (WHERE j.queue_paused)`+queueMatch,
			f.Engine, f.Priority, f.Search).Scan(&page.SnapshotAt, &page.Waiting, &page.Delayed, &page.Paused); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT j.id,j.client_id,coalesce(c.name,''),j.operation,j.engine,j.source_format,
            j.target_format,j.created_at,j.protocol_deadline,j.not_before,
            CASE WHEN j.queue_paused THEN 'paused' WHEN j.not_before>now() THEN 'delayed' ELSE 'waiting' END,
            j.priority,j.xmin::text`+queueMatch+`
            AND ($4::text='' OR $4=CASE WHEN j.queue_paused THEN 'paused'
                WHEN j.not_before>now() THEN 'delayed' ELSE 'waiting' END)
            AND ($5::int IS NULL OR j.priority<$5 OR
                (j.priority=$5 AND (j.created_at,j.id)>($6::timestamptz,$7::uuid)))
            ORDER BY j.priority DESC,j.created_at,j.id LIMIT $8`,
			f.Engine, f.Priority, f.Search, f.State, level, created, id, f.Limit+1)
		if err != nil {
			return err
		}
		page.Jobs, err = pgx.CollectRows(rows, pgx.RowToStructByPos[QueueJob])
		return err
	})
	if err == nil && len(page.Jobs) > f.Limit {
		page.Jobs = page.Jobs[:f.Limit]
		last := page.Jobs[f.Limit-1]
		token := EncodeCursor(Cursor{Sort: "oldest", Query: f.scope(last.Priority), CreatedAt: last.CreatedAt, ID: last.ID})
		page.Next = &token
	}
	return page, err
}

type QueueEdit struct {
	ID       uuid.UUID
	Revision string
	Action   string
	Priority int
}

var ErrQueueChanged = errors.New("queue entry changed")

// xmin is an opaque optimistic concurrency token for this live row. The lock
// is shared with claims, cancellations and step transitions. Re-reading status
// under it prevents an old operator form from canceling a running attempt.
func (e QueueEdit) lock(ctx context.Context, tx pgx.Tx) (int, bool, error) {
	var priority int
	var paused, valid bool
	err := tx.QueryRow(ctx, `SELECT j.priority,j.queue_paused,coalesce((`+visibleQueue+`)
        AND j.xmin::text=$2 AND j.protocol_deadline>clock_timestamp(),false)
        FROM jobs j WHERE j.id=$1 AND j.dispatch_owner='protocol' FOR UPDATE`, e.ID, e.Revision).Scan(&priority, &paused, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, ErrNotFound
	}
	if err != nil {
		return 0, false, err
	}
	if !valid {
		return 0, false, ErrQueueChanged
	}
	return priority, paused, nil
}

func (r *Repo) EditQueue(ctx context.Context, e QueueEdit) error {
	if e.Action == "cancel" {
		err := r.cancel(ctx, e.ID, &e)
		if errors.Is(err, errIllegalTransition) {
			return ErrQueueChanged
		}
		return err
	}
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		priority, paused, err := e.lock(ctx, tx)
		if err != nil {
			return err
		}
		event := audit.Event{TargetID: &e.ID}
		switch e.Action {
		case "pause", "resume":
			if paused == (e.Action == "pause") {
				return nil
			}
			paused = !paused
			event.Action = "job.resumed"
			if paused {
				event.Action = "job.paused"
			}
		case "priority":
			if e.Priority < -1 || e.Priority > 1 {
				return errors.New("invalid queue priority")
			}
			if priority == e.Priority {
				return nil
			}
			old, next := strconv.Itoa(priority), strconv.Itoa(e.Priority)
			event.Action = "job.priority_changed"
			event.Details.Changes = []audit.Change{{Field: "priority", Before: &old, After: &next}}
			priority = e.Priority
		default:
			return errors.New("invalid queue action")
		}
		if _, err := tx.Exec(ctx, `UPDATE jobs SET priority=$2,queue_paused=$3 WHERE id=$1`, e.ID, priority, paused); err != nil {
			return err
		}
		return audit.Record(ctx, tx, event)
	})
}
