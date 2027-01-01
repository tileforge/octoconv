package accounts

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// checkActor runs after body decoding and hashing. Serialize administrative
// changes for the same operator client before locking user rows, including
// when two admins are editing each other. A key has no personal session.
func checkActor(ctx context.Context, tx pgx.Tx, actor Actor, admin bool) error {
	var epoch int64
	err := tx.QueryRow(ctx, `SELECT workspace_epoch FROM clients WHERE id=$1 AND disabled_at IS NULL FOR UPDATE`, actor.ClientID).Scan(&epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrDenied
	}
	if err != nil {
		return err
	}
	if actor.UserID == uuid.Nil && actor.SessionID == uuid.Nil && admin {
		return nil
	}
	var allowed bool
	err = tx.QueryRow(ctx, `SELECT true FROM workspace_users u JOIN workspace_sessions s ON s.user_id=u.id
 WHERE u.id=$1 AND u.client_id=$2 AND u.enabled AND (NOT $3 OR u.role='admin')
 AND s.id=$4 AND s.client_epoch=$5 AND s.user_revision=u.revision
 AND s.expires_at>clock_timestamp() FOR SHARE OF u,s`,
		actor.UserID, actor.ClientID, admin, actor.SessionID, epoch).Scan(&allowed)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrDenied
	}
	return err
}

// Recover disables restored passwords and sessions once per new Standalone
// restore. The marker lives outside PostgreSQL and is replaced on every
// restore. Recording it in the transaction makes normal restarts idempotent.
func Recover(ctx context.Context, pool *pgxpool.Pool, marker string) error {
	id, err := uuid.Parse(marker)
	if err != nil || id == uuid.Nil {
		return errors.New("invalid workspace recovery marker")
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		result, err := tx.Exec(ctx, `INSERT INTO workspace_recoveries(id) VALUES($1) ON CONFLICT DO NOTHING`, id)
		if err != nil || result.RowsAffected() == 0 {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE workspace_users SET enabled=false, password_hash=NULL, revision=gen_random_uuid()`); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM workspace_sessions`)
		return err
	})
}
