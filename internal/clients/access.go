package clients

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tileforge/octoconv/internal/audit"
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
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{Action: "key.issued", TargetID: &id, Details: audit.Details{Slot: "named", KeyID: &keyID}})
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
		action := "client.disabled"
		if enabled {
			action = "client.enabled"
		}
		return audit.Record(ctx, tx, audit.Event{Action: action, TargetID: &id})
	})
}

// Match the secondary slot's issuance ID so a stale confirmation cannot
// revoke a replacement key. Pre-migration CLI keys use the slot name.
func (r *Repo) RevokeAccessKey(ctx context.Context, id uuid.UUID, ref string) error {
	return r.withManagedClient(ctx, id, func(tx pgx.Tx, _ bool) error {
		return revokeKey(ctx, tx, id, ref, false)
	})
}

// Enabled checks a client at dispatch time, independently of the credential
// used to create a shared rule. No API key is stored in the automation queue.
func (r *Repo) Enabled(ctx context.Context, id uuid.UUID) (bool, error) {
	var enabled bool
	err := r.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM clients WHERE id=$1 AND disabled_at IS NULL)", id).Scan(&enabled)
	if err != nil {
		return false, fmt.Errorf("check enabled client: %w", err)
	}
	return enabled, nil
}
