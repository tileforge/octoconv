package clients

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tileforge/octoconv/internal/audit"
)

// Both writers hold the client lock. The CLI addresses a slot, while HTTP
// revocations must still match the issuance shown in the client directory.
func revokeKey(ctx context.Context, tx pgx.Tx, id uuid.UUID, ref string, bySlot bool) error {
	var slot string
	var keyID *uuid.UUID
	var revoked bool
	if ref != "primary" && ref != "secondary" {
		key, err := uuid.Parse(ref)
		if err != nil || key == uuid.Nil {
			return ErrNotFound
		}
		ref = key.String()
	}
	err := tx.QueryRow(ctx, `
  SELECT 'primary',NULL::uuid,primary_revoked_at IS NOT NULL FROM clients
    WHERE id=$1 AND $2::text='primary' AND api_key_hash IS NOT NULL
  UNION ALL
  SELECT 'secondary',secondary_key_id,secondary_revoked_at IS NOT NULL FROM clients
    WHERE id=$1 AND api_key_hash_secondary IS NOT NULL
      AND (($3 AND $2='secondary') OR $2=COALESCE(secondary_key_id::text,'secondary'))
  UNION ALL
  SELECT 'named',id,revoked_at IS NOT NULL FROM client_api_keys
    WHERE client_id=$1 AND id::text=$2`, id, ref, bySlot).Scan(&slot, &keyID, &revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		if bySlot {
			return nil
		}
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read key metadata: %w", err)
	}
	if revoked {
		return nil
	}
	switch slot {
	case "primary":
		_, err = tx.Exec(ctx, "UPDATE clients SET primary_revoked_at=now() WHERE id=$1", id)
	case "secondary":
		_, err = tx.Exec(ctx, "UPDATE clients SET secondary_revoked_at=now() WHERE id=$1", id)
	case "named":
		_, err = tx.Exec(ctx, "UPDATE client_api_keys SET revoked_at=now() WHERE client_id=$1 AND id=$2", id, keyID)
	}
	if err != nil {
		return fmt.Errorf("revoke key: %w", err)
	}
	return audit.Record(ctx, tx, audit.Event{Action: "key.revoked", TargetID: &id, Details: audit.Details{Slot: slot, KeyID: keyID}})
}
