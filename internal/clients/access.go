package clients

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	ErrDisabled = errors.New("client disabled")
	ErrKeyName  = errors.New("key name in use")
)

// IssueKey serializes issuance with suspension of the account.
func (r *Repo) IssueKey(ctx context.Context, id uuid.UUID, name, hash string) (uuid.UUID, error) {
	var keyID uuid.UUID
	err := r.withManagedClient(ctx, id, func(tx pgx.Tx, enabled bool) error {
		if !enabled {
			return ErrDisabled
		}
		err := tx.QueryRow(ctx, `INSERT INTO client_api_keys (client_id,name,key_hash)
   VALUES($1,$2,$3) RETURNING id`, id, name, hash).Scan(&keyID)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.ConstraintName == "client_api_keys_active_name" {
			return ErrKeyName
		}
		return err
	})
	return keyID, err
}

func (r *Repo) SetEnabled(ctx context.Context, id uuid.UUID, enabled bool) error {
	return r.withManagedClient(ctx, id, func(tx pgx.Tx, current bool) error {
		if current == enabled {
			return nil
		}
		_, err := tx.Exec(ctx, `UPDATE clients SET disabled_at=CASE WHEN $2 THEN NULL ELSE now() END WHERE id=$1`, id, enabled)
		if err != nil {
			return fmt.Errorf("change client access: %w", err)
		}
		return nil
	})
}

// Match the secondary slot's issuance ID so a stale confirmation cannot
// revoke a replacement key. Pre-migration CLI keys use the slot name.
func (r *Repo) RevokeAccessKey(ctx context.Context, id uuid.UUID, ref string) error {
	return r.withManagedClient(ctx, id, func(tx pgx.Tx, _ bool) error {
		var tag pgconn.CommandTag
		var err error
		if ref == "primary" {
			tag, err = tx.Exec(ctx, `UPDATE clients SET primary_revoked_at=COALESCE(primary_revoked_at,now())
   WHERE id=$1 AND api_key_hash IS NOT NULL`, id)
		} else if ref == "secondary" {
			tag, err = tx.Exec(ctx, `UPDATE clients SET secondary_revoked_at=COALESCE(secondary_revoked_at,now())
   WHERE id=$1 AND api_key_hash_secondary IS NOT NULL AND secondary_key_id IS NULL`, id)
		} else {
			keyID, parseErr := uuid.Parse(ref)
			if parseErr != nil || keyID == uuid.Nil {
				return ErrNotFound
			}
			tag, err = tx.Exec(ctx, `UPDATE client_api_keys SET revoked_at=COALESCE(revoked_at,now())
   WHERE client_id=$1 AND id=$2`, id, keyID)
			if err == nil && tag.RowsAffected() == 0 {
				tag, err = tx.Exec(ctx, `UPDATE clients SET secondary_revoked_at=COALESCE(secondary_revoked_at,now())
    WHERE id=$1 AND secondary_key_id=$2 AND api_key_hash_secondary IS NOT NULL`, id, keyID)
			}
		}
		if err != nil {
			return fmt.Errorf("revoke client key: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}
