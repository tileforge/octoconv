package storage

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tileforge/octoconv/internal/audit"
)

type Bucket interface {
	SetRetention(context.Context, int, int) error
	CurrentRetention(context.Context) (int, int, error)
	Usage(context.Context) (Usage, error)
}

type Admin struct {
	pool     *pgxpool.Pool
	bucket   Bucket
	scanning chan struct{}
}

func NewAdmin(pool *pgxpool.Pool, bucket Bucket) *Admin {
	return &Admin{pool: pool, bucket: bucket, scanning: make(chan struct{}, 1)}
}

func (a *Admin) Usage(ctx context.Context) (Usage, error) {
	select {
	case a.scanning <- struct{}{}:
		defer func() { <-a.scanning }()
	default:
		return Usage{}, errors.New("storage scan in progress")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return a.bucket.Usage(ctx)
}

type Policy struct {
	Revision    uuid.UUID `json:"revision"`
	Default     int       `json:"default_days"`
	Custom      bool      `json:"custom"`
	Uploads     int       `json:"uploads_days"`
	Results     int       `json:"results_days"`
	Applied     bool      `json:"applied"`
	guardInputs bool
}

var (
	ErrPending  = errors.New("storage lifecycle unconfirmed")
	ErrConflict = errors.New("storage settings changed")
	ErrInvalid  = errors.New("invalid retention")
	ErrInUse    = errors.New("old inputs still in use")
)

const selectPolicy = `SELECT revision,default_days,custom,uploads_days,results_days,applied,guard_inputs
  FROM storage_retention WHERE singleton`

func scanPolicy(r pgx.Row) (Policy, error) {
	var p Policy
	err := r.Scan(&p.Revision, &p.Default, &p.Custom, &p.Uploads, &p.Results, &p.Applied, &p.guardInputs)
	return p, err
}

func (a *Admin) Policy(ctx context.Context) (Policy, error) {
	return scanPolicy(a.pool.QueryRow(ctx, selectPolicy))
}

// Initialize preserves STORAGE_TTL semantics until an operator overrides
// both rules. Changing the fallback invalidates any open editor's revision.
func (a *Admin) Initialize(ctx context.Context, ttl time.Duration) error {
	days := defaultDays(ttl)
	_, err := a.pool.Exec(ctx, `INSERT INTO storage_retention AS s (default_days,uploads_days,results_days)
  VALUES($1,$1,$1) ON CONFLICT(singleton) DO UPDATE SET
    default_days=$1,revision=CASE WHEN s.default_days<>$1 THEN gen_random_uuid() ELSE s.revision END,applied=false,
    uploads_days=CASE WHEN s.custom THEN s.uploads_days ELSE $1 END,
    results_days=CASE WHEN s.custom THEN s.results_days ELSE $1 END
  WHERE s.guard_inputs OR s.default_days<>$1`, days)
	if err != nil {
		return err
	}
	_, err = a.apply(ctx, uuid.Nil)
	// The live rules differ and queued work uses an affected prefix.
	// Leave the saved policy pending so an operator can retry after drain.
	if errors.Is(err, ErrInUse) {
		return nil
	}
	return err
}

// apply is the only bucket writer. Always read the committed desired state
// under lock, including at startup. A failed write leaves the revision retryable.
func (a *Admin) apply(ctx context.Context, revision uuid.UUID) (Policy, error) {
	var p Policy
	err := pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		var err error
		p, err = scanPolicy(tx.QueryRow(ctx, selectPolicy+" FOR UPDATE"))
		if err != nil {
			return err
		}
		if revision != uuid.Nil && revision != p.Revision {
			return ErrConflict
		}
		// The DB acknowledgement can be stale after an older Core ran,
		// or absent if the process exited between the bucket PUT and commit.
		// Compare against the bucket on every managed write and restart.
		write := true
		if p.guardInputs {
			uploads, results, err := a.bucket.CurrentRetention(ctx)
			if err != nil {
				return fmt.Errorf("%w: check live expiration: %w", ErrPending, err)
			}
			write = uploads != p.Uploads || results != p.Results
			if err := protectInputs(ctx, tx, shorter(uploads, p.Uploads), shorter(results, p.Results)); err != nil {
				return err
			}
		}
		if write {
			if err = a.bucket.SetRetention(ctx, p.Uploads, p.Results); err != nil {
				if p.guardInputs {
					return fmt.Errorf("%w: write expiration: %w", ErrPending, err)
				}
				return fmt.Errorf("apply object expiration: %w", err)
			}
		}
		_, err = tx.Exec(ctx, `UPDATE storage_retention SET applied=true WHERE singleton`)
		return err
	})
	p.Applied = err == nil
	return p, err
}

// Zero explicitly disables expiration. The largest positive value preserves
// every whole-day STORAGE_TTL representable by a Go duration.
const maxDays = 106751

func shorter(before, after int) bool {
	return after > 0 && (before == 0 || after < before)
}

// A job timestamp cannot bound object age: uploads precede admission,
// and one workflow step can use a previous result. Refuse a shorter rule
// while either affected prefix is referenced, without a HEAD per object.
func protectInputs(ctx context.Context, tx pgx.Tx, uploads, results bool) error {
	if !uploads && !results {
		return nil
	}
	var busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(
      SELECT 1 FROM jobs j
      JOIN LATERAL (
        SELECT object_key FROM job_inputs WHERE job_id=j.id
        UNION ALL
        SELECT object_key FROM workflow_step_results WHERE job_id=j.id
      ) AS input ON true
      WHERE j.status IN ('queued','active')
      AND (($1 AND input.object_key LIKE 'uploads/%') OR ($2 AND input.object_key LIKE 'results/%'))
    )`, uploads, results).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return ErrInUse
	}
	return nil
}

func (a *Admin) Update(ctx context.Context, revision uuid.UUID, uploads, results int, custom, confirmed bool) (Policy, error) {
	if revision == uuid.Nil || uploads < 0 || results < 0 || uploads > maxDays || results > maxDays {
		return Policy{}, ErrInvalid
	}
	var saved Policy
	err := pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		before, err := scanPolicy(tx.QueryRow(ctx, selectPolicy+" FOR UPDATE"))
		if err != nil {
			return err
		}
		if before.Revision != revision {
			return ErrConflict
		}
		if !custom && (uploads != before.Default || results != before.Default) {
			return ErrInvalid
		}
		if (shorter(before.Uploads, uploads) || shorter(before.Results, results) || !before.Applied) && !confirmed {
			return ErrInvalid
		}
		if before.Applied {
			if err := protectInputs(ctx, tx, shorter(before.Uploads, uploads), shorter(before.Results, results)); err != nil {
				return err
			}
		}
		saved = before
		if before.Uploads == uploads && before.Results == results && before.Custom == custom {
			return nil
		}
		saved = Policy{Revision: uuid.New(), Default: before.Default, Uploads: uploads, Results: results, Custom: custom}
		_, err = tx.Exec(ctx, `UPDATE storage_retention SET revision=$1,custom=$2,uploads_days=$3,
      results_days=$4,applied=false,guard_inputs=true WHERE singleton`, saved.Revision, custom, uploads, results)
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{Action: "storage.retention_changed", Name: "OctoConv", Details: audit.Details{Changes: policyChanges(before, saved)}})
	})
	if err != nil || saved.Applied {
		return saved, err
	}
	// Never apply a change before its audit transaction commits. Distinguish
	// a committed setting awaiting S3 from a rejected or stale request.
	applied, err := a.apply(ctx, saved.Revision)
	if err != nil && saved.Revision == revision && errors.Is(err, ErrInUse) {
		return Policy{}, err
	}
	if err != nil {
		// Even a superseded revision was committed. Only pre-commit
		// conflicts are 409. Return the accepted revision for a fresh read.
		return saved, nil
	}
	return applied, err
}

func policyChanges(before, after Policy) []audit.Change {
	var changes []audit.Change
	add := func(field, old, next string) {
		if old != next {
			changes = append(changes, audit.Change{Field: field, Before: &old, After: &next})
		}
	}
	add("uploads_days", strconv.Itoa(before.Uploads), strconv.Itoa(after.Uploads))
	add("results_days", strconv.Itoa(before.Results), strconv.Itoa(after.Results))
	add("custom", strconv.FormatBool(before.Custom), strconv.FormatBool(after.Custom))
	return changes
}
