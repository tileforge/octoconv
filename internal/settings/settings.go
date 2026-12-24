// Package settings stores installation-wide overrides shared by Core replicas.
package settings

import (
	"context"
	"errors"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tileforge/octoconv/internal/audit"
)

type Policy struct {
	Revision    uuid.UUID `json:"revision"`
	AcceptJobs  bool      `json:"accept_jobs"`
	UploadMiB   *int      `json:"upload_mib"`
	LinkMinutes *int      `json:"link_minutes"`
	PageSize    *int      `json:"page_size"`
}

type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

var (
	ErrStale = errors.New("server settings changed")
	ErrLimit = errors.New("server setting outside host limits")
)

const selectPolicy = `SELECT revision,accept_jobs,upload_mib,link_minutes,page_size
 FROM server_settings WHERE singleton`

func scan(row pgx.Row) (Policy, error) {
	var p Policy
	err := row.Scan(&p.Revision, &p.AcceptJobs, &p.UploadMiB, &p.LinkMinutes, &p.PageSize)
	return p, err
}

func (s *Store) Read(ctx context.Context) (Policy, error) {
	return scan(s.pool.QueryRow(ctx, selectPolicy))
}

type Bounds struct {
	UploadMiB   int `json:"upload_mib"`
	LinkMinutes int `json:"link_minutes"`
	PageSize    int `json:"page_size"`
}

// A saved cap can outlive a host configuration change. Allow it to stay
// untouched during an unrelated edit. Core always clamps it on use.
func valid(old, next *int, max int) bool {
	return next == nil || (*next > 0 && (*next <= max || old != nil && *next == *old))
}

func (s *Store) Save(ctx context.Context, next Policy, max Bounds) (Policy, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		current, err := scan(tx.QueryRow(ctx, selectPolicy+" FOR UPDATE"))
		if err != nil {
			return err
		}
		if current.Revision != next.Revision {
			return ErrStale
		}
		if !valid(current.UploadMiB, next.UploadMiB, max.UploadMiB) || !valid(current.LinkMinutes, next.LinkMinutes, max.LinkMinutes) || !valid(current.PageSize, next.PageSize, max.PageSize) {
			return ErrLimit
		}
		changes := diff(current, next)
		if len(changes) == 0 {
			return nil
		}
		err = tx.QueryRow(ctx, `UPDATE server_settings SET revision=gen_random_uuid(),
   accept_jobs=$1, upload_mib=$2, link_minutes=$3, page_size=$4
   WHERE singleton RETURNING revision`, next.AcceptJobs, next.UploadMiB, next.LinkMinutes, next.PageSize).Scan(&next.Revision)
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{Action: "settings.changed", Name: "Core", Details: audit.Details{Changes: changes}})
	})
	return next, err
}

func diff(a, b Policy) []audit.Change {
	var out []audit.Change
	if a.AcceptJobs != b.AcceptJobs {
		from, to := strconv.FormatBool(a.AcceptJobs), strconv.FormatBool(b.AcceptJobs)
		out = append(out, audit.Change{Field: "accept_jobs", Before: &from, After: &to})
	}
	number := func(n *int) *string {
		if n == nil {
			return nil
		}
		v := strconv.Itoa(*n)
		return &v
	}
	add := func(field string, old, next *int) {
		if old == nil && next == nil || old != nil && next != nil && *old == *next {
			return
		}
		out = append(out, audit.Change{Field: field, Before: number(old), After: number(next)})
	}
	add("upload_mib", a.UploadMiB, b.UploadMiB)
	add("link_minutes", a.LinkMinutes, b.LinkMinutes)
	add("page_size", a.PageSize, b.PageSize)
	return out
}
