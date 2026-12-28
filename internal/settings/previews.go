package settings

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/tileforge/octoconv/internal/audit"
)

// Gallery is safe to include in the authenticated format directory.
type Gallery struct {
	Enabled bool   `json:"enabled"`
	Width   int    `json:"width"`
	Format  string `json:"format"`
	CADMode string `json:"cad_mode"`
}

type PreviewPolicy struct {
	Gallery
	Revision     int64 `json:"revision,string"`
	CacheEpoch   int64 `json:"-"`
	CacheMinutes int   `json:"cache_minutes"`
	CacheMiB     int   `json:"cache_mib"`
	CacheEntries int   `json:"cache_entries"`
}

func DefaultPreviews() PreviewPolicy {
	return PreviewPolicy{Gallery: Gallery{Enabled: true, Width: 384, Format: "webp", CADMode: "technical"},
		CacheMinutes: 10, CacheMiB: 32, CacheEntries: 128}
}

func (p PreviewPolicy) valid() bool {
	return p.Width >= 128 && p.Width <= 768 && (p.Format == "webp" || p.Format == "png") &&
		(p.CADMode == "technical" || p.CADMode == "realistic") &&
		p.CacheMinutes >= 1 && p.CacheMinutes <= 1440 && p.CacheMiB >= 0 && p.CacheMiB <= 256 &&
		p.CacheEntries >= 1 && p.CacheEntries <= 1024
}

const selectPreviews = `SELECT revision,cache_epoch,enabled,width,format,cad_mode,cache_minutes,cache_mib,cache_entries
 FROM preview_settings WHERE singleton`

func scanPreviews(row pgx.Row) (PreviewPolicy, error) {
	var p PreviewPolicy
	err := row.Scan(&p.Revision, &p.CacheEpoch, &p.Enabled, &p.Width, &p.Format, &p.CADMode, &p.CacheMinutes, &p.CacheMiB, &p.CacheEntries)
	return p, err
}

func (s *Store) ReadPreviews(ctx context.Context) (PreviewPolicy, error) {
	return scanPreviews(s.pool.QueryRow(ctx, selectPreviews))
}

func (s *Store) SavePreviews(ctx context.Context, next PreviewPolicy) (PreviewPolicy, error) {
	if !next.valid() {
		return PreviewPolicy{}, ErrLimit
	}
	return s.updatePreviews(ctx, next.Revision, &next)
}

func (s *Store) ClearPreviews(ctx context.Context, revision int64) (PreviewPolicy, error) {
	return s.updatePreviews(ctx, revision, nil)
}

// A clear advances an epoch shared by replicas. A later policy edit must
// preserve the epoch even if a replica has not observed the clear yet.
func (s *Store) updatePreviews(ctx context.Context, revision int64, edit *PreviewPolicy) (PreviewPolicy, error) {
	var next PreviewPolicy
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := scanPreviews(tx.QueryRow(ctx, selectPreviews+" FOR UPDATE"))
		if err != nil {
			return err
		}
		if old.Revision != revision {
			return ErrStale
		}
		var changes []audit.Change
		if edit == nil {
			next = old
			next.CacheEpoch++
			cleared := "true"
			changes = []audit.Change{{Field: "preview_cache_cleared", After: &cleared}}
		} else {
			next = *edit
			next.CacheEpoch = old.CacheEpoch
			changes = previewDiff(old, next)
			if len(changes) == 0 {
				return nil
			}
			if old.Enabled && !next.Enabled {
				next.CacheEpoch++
			}
		}
		err = tx.QueryRow(ctx, `UPDATE preview_settings SET revision=revision+1,cache_epoch=$1,
    enabled=$2,width=$3,format=$4,cad_mode=$5,cache_minutes=$6,cache_mib=$7,cache_entries=$8
    WHERE singleton RETURNING revision`, next.CacheEpoch, next.Enabled, next.Width, next.Format, next.CADMode,
			next.CacheMinutes, next.CacheMiB, next.CacheEntries).Scan(&next.Revision)
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{Action: "settings.changed", Name: "Core", Details: audit.Details{Changes: changes}})
	})
	return next, err
}

func previewDiff(old, next PreviewPolicy) []audit.Change {
	var changes []audit.Change
	add := func(field, before, after string) {
		if before != after {
			changes = append(changes, audit.Change{Field: field, Before: &before, After: &after})
		}
	}
	add("preview_enabled", strconv.FormatBool(old.Enabled), strconv.FormatBool(next.Enabled))
	add("preview_width", strconv.Itoa(old.Width), strconv.Itoa(next.Width))
	add("preview_format", old.Format, next.Format)
	add("preview_cad_mode", old.CADMode, next.CADMode)
	add("preview_cache_minutes", strconv.Itoa(old.CacheMinutes), strconv.Itoa(next.CacheMinutes))
	add("preview_cache_mib", strconv.Itoa(old.CacheMiB), strconv.Itoa(next.CacheMiB))
	add("preview_cache_entries", strconv.Itoa(old.CacheEntries), strconv.Itoa(next.CacheEntries))
	return changes
}
