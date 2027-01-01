package clients

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tileforge/octoconv/internal/audit"
)

// ErrNotFound is returned when a client (or an active key digest) does not exist.
var ErrNotFound = errors.New("client not found")

// Repo is the clients repository backed by a pgx pool.
type Repo struct {
	pool *pgxpool.Pool
}

// NewRepo wraps a pgx pool.
func NewRepo(pool *pgxpool.Pool) *Repo {
	return &Repo{pool: pool}
}

// Create inserts a new client with its primary key digest already set,
// returning the generated client id.
func (r *Repo) Create(ctx context.Context, name string, primaryKeyHash string) (uuid.UUID, error) {
	return r.createClient(ctx, name, primaryKeyHash, false)
}

func (r *Repo) createClient(ctx context.Context, name, hash string, managed bool) (uuid.UUID, error) {
	var id uuid.UUID
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO clients(name,api_key_hash,primary_issued_by_api)
   VALUES($1,$2,$3) RETURNING id`, name, hash, managed).Scan(&id); err != nil {
			return fmt.Errorf("insert client: %w", err)
		}
		return audit.Record(ctx, tx, audit.Event{Action: "client.created", TargetID: &id, Details: audit.Details{Slot: "primary"}})
	})
	if err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

// GetByKeyHash is the per-request auth lookup: it resolves a client by a
// salted key digest, matching any active key of an enabled client. This is
// the only comparison of key-derived material, and it always operates on
// salted SHA-256 digests, never raw keys.
func (r *Repo) GetByKeyHash(ctx context.Context, keyHash string) (*Client, error) {
	var c Client
	err := r.pool.QueryRow(ctx, `
		SELECT id, name FROM clients
		WHERE disabled_at IS NULL AND (
            (api_key_hash = $1 AND primary_revoked_at IS NULL)
            OR (api_key_hash_secondary = $1 AND secondary_revoked_at IS NULL))
        UNION ALL
        SELECT c.id,c.name FROM client_api_keys k JOIN clients c ON c.id=k.client_id
        WHERE k.key_hash=$1 AND k.revoked_at IS NULL AND c.disabled_at IS NULL`,
		keyHash,
	).Scan(&c.ID, &c.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get client by key hash: %w", err)
	}
	return &c, nil
}

// AddSecondaryKey activates a second key slot for zero-downtime rotation
// (AUTH-05). It fails if the secondary slot is already populated with an
// active (non-revoked) key. Named integration keys are independent.
func (r *Repo) AddSecondaryKey(ctx context.Context, clientID uuid.UUID, keyHash string) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var existingHash *string
		var revokedAt *time.Time
		if err := tx.QueryRow(ctx,
			`SELECT api_key_hash_secondary, secondary_revoked_at FROM clients WHERE id = $1 FOR UPDATE`,
			clientID,
		).Scan(&existingHash, &revokedAt); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock client: %w", err)
		}

		if existingHash != nil && revokedAt == nil {
			return fmt.Errorf("client %s already has an active secondary key", clientID)
		}

		var key uuid.UUID
		if err := tx.QueryRow(ctx, `UPDATE clients SET api_key_hash_secondary=$2,secondary_revoked_at=NULL
  WHERE id=$1 RETURNING secondary_key_id`, clientID, keyHash).Scan(&key); err != nil {
			return fmt.Errorf("add secondary key: %w", err)
		}
		return audit.Record(ctx, tx, audit.Event{Action: "key.issued", TargetID: &clientID, Details: audit.Details{Slot: "secondary", KeyID: &key}})
	})
}

// RevokeKey marks the given key slot ("primary" or "secondary") inactive by
// stamping its revoked-at timestamp. The client row and its history are never
// deleted, so past job history tied to this client survives revocation (D-05).
func (r *Repo) RevokeKey(ctx context.Context, clientID uuid.UUID, slot string) error {
	if slot != "primary" && slot != "secondary" {
		return fmt.Errorf("invalid key slot %q: must be \"primary\" or \"secondary\"", slot)
	}
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM clients WHERE id=$1 FOR UPDATE)`, clientID).Scan(&exists); err != nil {
			return fmt.Errorf("lock client: %w", err)
		}
		if !exists {
			return ErrNotFound
		}
		return revokeKey(ctx, tx, clientID, slot, true)
	})
}
