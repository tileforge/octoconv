package clients

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tileforge/octoconv/internal/audit"
)

func capText[T int | int64](n *T) *string {
	if n == nil {
		return nil
	}
	s := fmt.Sprint(*n)
	return &s
}

func recordLimitChange(ctx context.Context, tx pgx.Tx, id uuid.UUID, old, next Limit) error {
	var changes []audit.Change
	if !sameCap(old.MaxConcurrent, next.MaxConcurrent) {
		changes = append(changes, audit.Change{Field: "max_concurrent", Before: capText(old.MaxConcurrent), After: capText(next.MaxConcurrent)})
	}
	if !sameCap(old.MaxDailyJobs, next.MaxDailyJobs) {
		changes = append(changes, audit.Change{Field: "max_daily_jobs", Before: capText(old.MaxDailyJobs), After: capText(next.MaxDailyJobs)})
	}
	if !sameCap(old.MaxDailyBytes, next.MaxDailyBytes) {
		changes = append(changes, audit.Change{Field: "max_daily_bytes", Before: capText(old.MaxDailyBytes), After: capText(next.MaxDailyBytes)})
	}
	if len(changes) == 0 {
		return nil
	}
	return audit.Record(ctx, tx, audit.Event{Action: "limits.changed", TargetID: &id, Details: audit.Details{Engine: next.Engine, Changes: changes}})
}

func (r *Repo) writeSingleLimit(ctx context.Context, id uuid.UUID, next Limit, clear bool) error {
	return r.withQuotaWriter(ctx, id, func(tx pgx.Tx) error {
		var old Limit
		err := tx.QueryRow(ctx, `SELECT max_concurrent,max_daily_jobs,max_daily_bytes FROM client_limits
    WHERE client_id=$1 AND engine=$2 FOR UPDATE`, id, next.Engine).Scan(&old.MaxConcurrent, &old.MaxDailyJobs, &old.MaxDailyBytes)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read previous limits: %w", err)
		}
		if clear {
			err = clearLimit(ctx, tx, id, next.Engine)
		} else {
			err = setLimit(ctx, tx, id, next)
		}
		if err != nil {
			return err
		}
		return recordLimitChange(ctx, tx, id, old, next)
	})
}

func recordMode(ctx context.Context, tx pgx.Tx, id uuid.UUID, old, next string) error {
	if old == next {
		return nil
	}
	if err := setEnforcementMode(ctx, tx, id, next); err != nil {
		return err
	}
	return audit.Record(ctx, tx, audit.Event{Action: "limits.mode", TargetID: &id,
		Details: audit.Details{Changes: []audit.Change{{Field: "enforcement_mode", Before: &old, After: &next}}}})
}
