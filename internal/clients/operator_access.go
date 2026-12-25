package clients

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrOperator = errors.New("operator account is read-only")

// ProtectOperators reserves dedicated CLI identities before serving requests.
// Protection survives removal from a single replica's allowlist. It never
// grants rights: only the local operator allowlist can do that.
func (r *Repo) ProtectOperators(ctx context.Context, operators map[uuid.UUID]struct{}) error {
	if len(operators) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, 0, len(operators))
	for id := range operators {
		ids = append(ids, id)
	}
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		// Lock in stable order against other startups and all management writes.
		// Read credentials in a fresh snapshot after any racing issue has committed.
		if _, err := tx.Exec(ctx, "SELECT id FROM clients WHERE id=ANY($1) ORDER BY id FOR UPDATE", ids); err != nil {
			return fmt.Errorf("lock operator accounts: %w", err)
		}
		var conflict bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (
   SELECT 1 FROM clients c WHERE c.id=ANY($1) AND (
    c.disabled_at IS NOT NULL OR (c.primary_issued_by_api AND c.primary_revoked_at IS NULL)
    OR EXISTS (SELECT 1 FROM client_api_keys k WHERE k.client_id=c.id AND k.revoked_at IS NULL)
   ))`, ids).Scan(&conflict); err != nil {
			return fmt.Errorf("check operator credentials: %w", err)
		}
		if conflict {
			return errors.New("OPERATOR_CLIENT_IDS requires enabled clients without active API-issued credentials, use a dedicated CLI client")
		}
		_, err := tx.Exec(ctx, `UPDATE clients SET operator_protected=true
       WHERE id=ANY($1) AND NOT operator_protected`, ids)
		return err
	})
}

// CreateManaged records credential provenance. Existing and CLI-created
// primary keys remain eligible for operator access.
func (r *Repo) CreateManaged(ctx context.Context, name, hash string) (uuid.UUID, error) {
	return r.createClient(ctx, name, hash, true)
}

func (r *Repo) withManagedClient(ctx context.Context, id uuid.UUID, fn func(pgx.Tx, bool) error) error {
	// Suspension must see sessions committed while waiting on the client
	// lock, even on installations with a repeatable-read server default.
	return pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var enabled, protected bool
		err := tx.QueryRow(ctx, `SELECT disabled_at IS NULL,operator_protected
   FROM clients WHERE id=$1 FOR UPDATE`, id).Scan(&enabled, &protected)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock client: %w", err)
		}
		if protected {
			return ErrOperator
		}
		return fn(tx, enabled)
	})
}
