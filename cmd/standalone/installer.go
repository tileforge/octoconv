package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var errPackageBusy = errors.New("worker package has active slots")

// This command runs inside Core via local docker exec. Never infer a
// remotely enrolled identity from the caller's input.
func installerGate(ctx context.Context, profile, action string) error {
	if action != "open" && action != "close" {
		return errors.New("invalid package gate action")
	}
	var ids []uuid.UUID
	for _, w := range catalog {
		if w.profile() != profile {
			continue
		}
		id, _, err := approvedFiles("/identity", w)
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return errors.New("unknown worker package")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	pool, err := operatorPool(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	return switchPackage(ctx, pool, ids, action == "open")
}

// The claim transaction locks the same identity before taking a slot.
// Lock all CAD roles together, then read committed holds in a fresh snapshot.
// Releasing a hold never changes dispatch_enabled, operator_paused or
// revoked_at. A revoked role must not prevent release of its siblings.
func switchPackage(ctx context.Context, pool *pgxpool.Pool, ids []uuid.UUID, enable bool) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `SELECT worker_id FROM worker_identities
 WHERE worker_id=ANY($1) AND ($2 OR revoked_at IS NULL) ORDER BY worker_id FOR UPDATE`, ids, enable)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != int64(len(ids)) {
			return fmt.Errorf("missing or revoked worker identity")
		}
		if !enable {
			keys := make([]string, len(ids))
			for i, id := range ids {
				keys[i] = id.String()
			}
			var busy bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM worker_slot_holds WHERE owner_key=ANY($1) AND released_at IS NULL)", keys).Scan(&busy); err != nil {
				return err
			}
			if busy {
				return errPackageBusy
			}
		}
		_, err = tx.Exec(ctx, "UPDATE worker_identities SET installer_paused=$2 WHERE worker_id=ANY($1)", ids, !enable)
		return err
	})
}
