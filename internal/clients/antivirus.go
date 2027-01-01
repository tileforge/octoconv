package clients

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tileforge/octoconv/internal/audit"
)

const (
	ScanDisabled = "disabled"
	ScanOptional = "optional"
	ScanRequired = "required"
)

var ErrScanModeChanged = errors.New("antivirus policy changed")

func ValidScanMode(v string) bool {
	return v == ScanDisabled || v == ScanOptional || v == ScanRequired
}

func (r *Repo) ScanMode(ctx context.Context, id uuid.UUID) (string, error) {
	var mode string
	err := r.pool.QueryRow(ctx, "SELECT antivirus_mode FROM clients WHERE id=$1", id).Scan(&mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return mode, err
}

// Guard against a stale admin tab silently downgrading a mandatory check.
func (r *Repo) SetScanMode(ctx context.Context, id uuid.UUID, previous, next string) error {
	if !ValidScanMode(previous) || !ValidScanMode(next) {
		return errors.New("invalid antivirus policy")
	}
	return r.withManagedClient(ctx, id, func(tx pgx.Tx, _ bool) error {
		var name string
		err := tx.QueryRow(ctx, `UPDATE clients SET antivirus_mode=$2
    WHERE id=$1 AND antivirus_mode=$3 RETURNING name`, id, next, previous).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrScanModeChanged
		}
		if err != nil {
			return err
		}
		if previous == next {
			return nil
		}
		return audit.Record(ctx, tx, audit.Event{
			Action: "settings.changed", TargetID: &id, Name: name,
			Details: audit.Details{Changes: []audit.Change{{Field: "antivirus_mode", Before: &previous, After: &next}}},
		})
	})
}
