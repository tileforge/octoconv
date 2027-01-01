package clients

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type limitStore interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

var ErrLimitsChanged = errors.New("client limits changed")

type QuotaSettings struct {
	Revision string
	Mode     string
	Limits   []Limit
}

func (r *Repo) ClientLimits(ctx context.Context, id uuid.UUID) (QuotaSettings, error) {
	return readClientLimits(ctx, r.pool, id)
}

func readClientLimits(ctx context.Context, db limitStore, id uuid.UUID) (QuotaSettings, error) {
	rows, err := listAllLimits(ctx, db, &id)
	if err != nil {
		return QuotaSettings{}, err
	}
	if len(rows) == 0 {
		return QuotaSettings{}, ErrNotFound
	}
	settings := QuotaSettings{Mode: rows[0].EnforcementMode}
	for _, row := range rows {
		if row.Engine != nil {
			settings.Limits = append(settings.Limits, Limit{Engine: *row.Engine, MaxConcurrent: row.MaxConcurrent, MaxDailyJobs: row.MaxDailyJobs, MaxDailyBytes: row.MaxDailyBytes})
		}
	}
	// Hash the ordered effective inputs, including the owner, so edits from
	// older command-line tools also invalidate open forms without a migration.
	data, err := json.Marshal(settings)
	if err != nil {
		return QuotaSettings{}, err
	}
	settings.Revision = fmt.Sprintf("%x", sha256.Sum256(append(id[:], data...)))
	return settings, nil
}

func sameCap[T comparable](a, b *T) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

// Match withManagedClient's lock order for CLI writers, without applying
// the HTTP-only operator restriction. Take the parent before touching the
// unique index even for a brand new engine, before the FK check would run.
func (r *Repo) withQuotaWriter(ctx context.Context, id uuid.UUID, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT id FROM clients WHERE id=$1 FOR UPDATE", id); err != nil {
			return fmt.Errorf("lock quota owner: %w", err)
		}
		return fn(tx)
	})
}

// SaveClientLimits atomically applies the known engine rows and client mode.
// Leave rows for engines outside this API version intact.
func (r *Repo) SaveClientLimits(ctx context.Context, id uuid.UUID, next QuotaSettings) error {
	return r.withManagedClient(ctx, id, func(tx pgx.Tx, _ bool) error {
		// Lock existing rows against command-line updates. The parent row lock
		// already covers concurrent inserts through the client_id foreign key.
		if _, err := tx.Exec(ctx, "SELECT engine FROM client_limits WHERE client_id=$1 ORDER BY engine FOR UPDATE", id); err != nil {
			return fmt.Errorf("lock client limits: %w", err)
		}
		prev, err := readClientLimits(ctx, tx, id)
		if err != nil {
			return err
		}
		if next.Revision != prev.Revision {
			return ErrLimitsChanged
		}
		existing := make(map[string]Limit, len(prev.Limits))
		for _, row := range prev.Limits {
			existing[row.Engine] = row
		}
		for _, row := range next.Limits {
			old := existing[row.Engine]
			if sameCap(old.MaxConcurrent, row.MaxConcurrent) && sameCap(old.MaxDailyJobs, row.MaxDailyJobs) && sameCap(old.MaxDailyBytes, row.MaxDailyBytes) {
				continue
			}
			if row.MaxConcurrent == nil && row.MaxDailyJobs == nil && row.MaxDailyBytes == nil {
				err = clearLimit(ctx, tx, id, row.Engine)
			} else {
				err = setLimit(ctx, tx, id, row)
			}
			if err != nil {
				return err
			}
			if err := recordLimitChange(ctx, tx, id, old, row); err != nil {
				return err
			}
		}
		return recordMode(ctx, tx, id, prev.Mode, next.Mode)
	})
}
