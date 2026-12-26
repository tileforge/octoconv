package accounts

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tileforge/octoconv/internal/audit"
)

// Bootstrap creates a dedicated, keyless operator and the first personal
// administrator together. This is a local CLI operation, never an API route.
func (s *Store) Bootstrap(ctx context.Context, client uuid.UUID, login, password string) error {
	login = strings.ToLower(strings.TrimSpace(login))
	if client == uuid.Nil || !s.validRole(Admin, client) || !loginPattern.MatchString(login) {
		return ErrInvalid
	}
	salt, hash, err := s.password(password)
	if err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Serialize with other setup processes and normal client creation.
		if _, err := tx.Exec(ctx, "LOCK TABLE clients, workspace_users IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
		var initialized bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM clients) OR EXISTS(SELECT FROM workspace_users)").Scan(&initialized); err != nil {
			return err
		}
		if initialized {
			return ErrConflict
		}
		if _, err := tx.Exec(ctx, "INSERT INTO clients(id,name,operator_protected) VALUES($1,'OctoConv',true)", client); err != nil {
			return err
		}
		if err := audit.Record(ctx, tx, audit.Event{Action: "client.created", TargetID: &client}); err != nil {
			return err
		}
		return insertUser(ctx, tx, Actor{ClientID: client}, client, login, Admin, salt, hash)
	})
}
