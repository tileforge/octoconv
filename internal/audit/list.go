package audit

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Entry struct {
	ID         string     `json:"id"`
	Time       time.Time  `json:"occurred_at"`
	Source     string     `json:"source"`
	ActorID    *uuid.UUID `json:"actor_id"`
	ActorName  string     `json:"actor_name"`
	Action     string     `json:"action"`
	TargetID   *uuid.UUID `json:"target_id"`
	TargetName string     `json:"target_name"`
	Details    Details    `json:"details"`
}

type Filter struct {
	IncludeNotifications    bool
	Category, Source, Query string
	Actor, Target           *uuid.UUID
	Days, Limit             int
	Before                  int64
}

type Page struct {
	Events     []Entry `json:"events"`
	NextCursor *string `json:"next_cursor"`
}

type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// List uses an exclusive ID boundary so new activity doesn't move rows
// between pages. Searches are literal, not SQL wildcard patterns.
func (s *Store) List(ctx context.Context, f Filter) (Page, error) {
	if f.Limit < 1 || f.Limit > 100 {
		return Page{}, fmt.Errorf("invalid audit page size")
	}
	source := "operator_events"
	if f.Category == "notifications" {
		source = "notification_events"
	} else if f.IncludeNotifications && f.Category == "" {
		source = "(SELECT * FROM operator_events UNION ALL SELECT * FROM notification_events)"
	}
	rows, err := s.pool.Query(ctx, `
  SELECT id::text,occurred_at,source,actor_id,actor_name,action,target_id,target_name,details
  FROM `+source+` e
  WHERE ($1::bigint=0 OR e.id<$1)
    AND ($2::text='' OR split_part(action,'.',1)=$2)
    AND ($3::text='' OR source=$3)
    AND ($4::uuid IS NULL OR actor_id=$4)
    AND ($5::uuid IS NULL OR target_id=$5)
    AND ($6::int=0 OR occurred_at >= (((now() AT TIME ZONE 'utc')::date-($6-1))::timestamp AT TIME ZONE 'utc'))
    AND ($7::text='' OR strpos(lower(actor_name),lower($7))>0 OR strpos(lower(target_name),lower($7))>0
         OR strpos(actor_id::text,lower($7))>0 OR strpos(target_id::text,lower($7))>0)
  ORDER BY e.id DESC LIMIT $8`, f.Before, f.Category, f.Source, f.Actor, f.Target, f.Days, f.Query, f.Limit+1)
	if err != nil {
		return Page{}, fmt.Errorf("list operator events: %w", err)
	}
	entries, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
	if err != nil {
		return Page{}, fmt.Errorf("read operator events: %w", err)
	}
	page := Page{Events: entries}
	if len(entries) > f.Limit {
		page.Events = entries[:f.Limit]
		cursor := page.Events[f.Limit-1].ID
		page.NextCursor = &cursor
	}
	return page, nil
}
