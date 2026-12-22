package clients

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Account contains only the metadata operators can see.
type Account struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	DisabledAt *time.Time `json:"disabled_at"`
	Operator   bool       `json:"operator"`
	Keys       []KeyInfo  `json:"keys"`
}

type KeyInfo struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	CreatedAt *time.Time `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at"`
}

// A single snapshot includes clients without keys and all issued key names.
// Older secondary keys have no recorded issuance time.
func (r *Repo) Accounts(ctx context.Context) ([]Account, error) {
	rows, err := r.pool.Query(ctx, `
  SELECT c.id,c.name,c.created_at,c.disabled_at,c.operator_protected,k.id,k.name,k.created_at,k.revoked_at
  FROM clients c
  LEFT JOIN LATERAL (
    SELECT 'primary'::text AS id, 'primary'::text AS name, c.created_at, c.primary_revoked_at AS revoked_at
    WHERE c.api_key_hash IS NOT NULL
    UNION ALL
    SELECT COALESCE(c.secondary_key_id::text,'secondary'),'secondary',c.secondary_issued_at,c.secondary_revoked_at
    WHERE c.api_key_hash_secondary IS NOT NULL
    UNION ALL
    SELECT id::text,name,created_at,revoked_at FROM client_api_keys WHERE client_id=c.id
  ) k ON true
  ORDER BY c.created_at DESC,c.id,k.created_at ASC NULLS LAST,k.id`)
	if err != nil {
		return nil, fmt.Errorf("list clients: %w", err)
	}
	defer rows.Close()
	accounts := []Account{}
	for rows.Next() {
		var account Account
		var key KeyInfo
		var ref, name *string
		if err := rows.Scan(&account.ID, &account.Name, &account.CreatedAt, &account.DisabledAt, &account.Operator, &ref, &name, &key.CreatedAt, &key.RevokedAt); err != nil {
			return nil, fmt.Errorf("read client: %w", err)
		}
		if len(accounts) == 0 || accounts[len(accounts)-1].ID != account.ID {
			account.Keys = []KeyInfo{}
			accounts = append(accounts, account)
		}
		if ref != nil {
			key.ID, key.Name = *ref, *name
			last := &accounts[len(accounts)-1]
			last.Keys = append(last.Keys, key)
		}
	}
	return accounts, rows.Err()
}
