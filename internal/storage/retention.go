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
    default_days=$1,revision=gen_random_uuid(),applied=false,
    uploads_days=CASE WHEN s.custom THEN s.uploads_days ELSE $1 END,
    results_days=CASE WHEN s.custom THEN s.results_days ELSE $1 END
  WHERE s.default_days<>$1`, days)
	if err != nil {
		return err
	}
	_, err = a.apply(ctx, uuid.Nil)
	// Let the queue drain under the previous rules. An operator can retry
	// the pending change once the old inputs are no longer needed.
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
		// Jobs can age into the cutoff after an earlier unsuccessful write.
		if p.guardInputs && p.Uploads > 0 {
			if err := protectInputs(ctx, tx, p.Uploads); err != nil {
				return err
			}
		}
		if err = a.bucket.SetRetention(ctx, p.Uploads, p.Results); err != nil {
			return fmt.Errorf("apply object expiration: %w", err)
		}
		_, err = tx.Exec(ctx, `UPDATE storage_retention SET applied=true,guard_inputs=false WHERE singleton`)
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

func protectInputs(ctx context.Context, tx pgx.Tx, uploads int) error {
	var busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE status IN ('queued','active')
        AND created_at <= now()-$1::interval)`, time.Duration(uploads)*24*time.Hour).Scan(&busy); err != nil {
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
		// Revalidate on retry only if an earlier change could shorten
		// uploads. A results-only edit must not block on old unrelated jobs.
		guardInputs := shorter(before.Uploads, uploads) || (before.guardInputs && uploads > 0)
		if guardInputs {
			if err := protectInputs(ctx, tx, uploads); err != nil {
				return err
			}
		}
		saved = before
		if before.Uploads == uploads && before.Results == results && before.Custom == custom {
			return nil
		}
		saved = Policy{Revision: uuid.New(), Default: before.Default, Uploads: uploads, Results: results, Custom: custom}
		_, err = tx.Exec(ctx, `UPDATE storage_retention SET revision=$1,custom=$2,uploads_days=$3,
      results_days=$4,applied=false,guard_inputs=$5 WHERE singleton`, saved.Revision, custom, uploads, results, guardInputs)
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
	if err != nil && !errors.Is(err, ErrConflict) {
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
