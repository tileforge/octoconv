package presets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tileforge/octoconv/internal/audit"
)

// Repo is the presets repository backed by a pgx pool.
type Repo struct {
	pool *pgxpool.Pool
}

// NewRepo wraps a pgx pool.
func NewRepo(pool *pgxpool.Pool) *Repo {
	return &Repo{pool: pool}
}

// CreateParams describes a new preset for (scope, client_id, name). Create
// inserts it at MAX(version)+1 across ALL rows (active and inactive) for that
// tuple -- a fresh name starts at version 1, and a previously-deactivated
// name is revived at the next version rather than reusing version 1.
// Operation is additive; an omitted value retains the legacy convert default.
type CreateParams struct {
	Name         string
	Scope        string
	ClientID     *uuid.UUID
	TargetFormat string
	Options      map[string]any
	Description  string
	Operation    string
}

// Resolve is the scope-precedence lookup (D-02/D-03/D-05): a client-scoped
// preset shadows a system preset of the same name for its owning client;
// system presets are usable by any client. All filtering (scope ownership,
// is_active, operation) lives in the SQL WHERE clause — there is no
// post-lookup Go ownership branch, so the nonexistent/inactive/cross-client
// miss cases are indistinguishable and all return ErrNotFound (T-18-01).
//
// Resolve is a plain non-locking SELECT; its is_active predicate is exactly
// the cheap re-check callers perform again immediately before the job-row
// insert (TOCTOU mitigation lives at the caller, not here).
func (r *Repo) Resolve(ctx context.Context, clientID uuid.UUID, name string) (*Preset, error) {
	var p Preset
	var targetFormat *string
	var optsJSON []byte
	err := r.pool.QueryRow(ctx, `
		SELECT id, name, version, scope, client_id, operation, target_format, options
		FROM presets
		WHERE name = $2 AND is_active AND operation IN ('convert','render','sanitize','storyboard','pdf')
		  AND ((scope='system' AND client_id IS NULL) OR (scope='user' AND client_id = $1))
		ORDER BY (scope='user') DESC, version DESC
		LIMIT 1`,
		clientID, name,
	).Scan(&p.ID, &p.Name, &p.Version, &p.Scope, &p.ClientID, &p.Operation, &targetFormat, &optsJSON)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("resolve preset %q: %w", name, err)
	}
	p.TargetFormat = deref(targetFormat)
	if err := json.Unmarshal(optsJSON, &p.Options); err != nil {
		return nil, fmt.Errorf("unmarshal preset options: %w", err)
	}
	return &p, nil
}

// Create inserts a preset at MAX(version)+1 across ALL rows (active and
// inactive) for (scope, client_id, name), operation defaulting to
// OperationConvert (D-05). A fresh name starts at version 1; a previously
// deactivated name is revived at the next version rather than colliding on
// the partial unique index, which covers inactive rows too (CR-01). It
// returns the generated id and version. The presets_scope_owner_chk DDL
// constraint enforces the scope/client_id invariant (system->NULL,
// user->non-NULL) rather than Go re-deriving it (T-18-03). If an ACTIVE
// version of the same (scope, client_id, name) already exists, Create
// returns a plain error instructing the operator to use Update instead
// (versions are immutable, D-04). A lost unique-index race (23505) is also
// mapped to ErrAlreadyExists as a backstop for older writers. Identity writes
// now share a transaction-level advisory lock before checking active versions.
func (r *Repo) Create(ctx context.Context, p CreateParams) (uuid.UUID, int, error) {
	raw, err := json.Marshal(p.Options)
	if err != nil {
		return uuid.Nil, 0, fmt.Errorf("marshal preset options: %w", err)
	}
	if p.Options == nil {
		raw = []byte("{}")
	}
	operation := p.Operation
	if operation == "" {
		operation = OperationConvert
	}
	var id uuid.UUID
	var version int
	err = pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := lockIdentity(ctx, tx, p.Scope, p.ClientID, p.Name); err != nil {
			return fmt.Errorf("lock preset identity: %w", err)
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM presets WHERE scope=$1 AND name=$2 AND is_active AND (client_id=$3 OR ($3::uuid IS NULL AND client_id IS NULL)))`, p.Scope, p.Name, p.ClientID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return ErrAlreadyExists
		}
		if err := tx.QueryRow(ctx, `INSERT INTO presets(name,version,scope,client_id,operation,target_format,options,description) SELECT $1,COALESCE(MAX(version),0)+1,$2,$3,$4,$5,$6,$7 FROM presets WHERE scope=$2 AND name=$1 AND (client_id=$3 OR ($3::uuid IS NULL AND client_id IS NULL)) RETURNING id,version`, p.Name, p.Scope, p.ClientID, operation, p.TargetFormat, raw, p.Description).Scan(&id, &version); err != nil {
			return err
		}
		if p.Scope == ScopeSystem {
			return audit.Record(ctx, tx, audit.Event{Action: "preset.created", TargetID: &id, Name: p.Name, Details: audit.Details{Version: version}})
		}
		return nil
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return uuid.Nil, 0, ErrAlreadyExists
		}
		return uuid.Nil, 0, err
	}
	return id, version, nil
}

// Update performs bump-on-update (D-04) in one transaction: it locks the
// current active row for (scope, clientID, name), deactivates it, and
// inserts a new row at version+1 with is_active=true. Returns ErrNotFound if
// no active row exists. Versions are immutable — Update never mutates an
// existing row's content, only its is_active flag.
func (r *Repo) Update(ctx context.Context, scope string, clientID *uuid.UUID, name, targetFormat string, options map[string]any, description string) (int, error) {
	return r.UpdateWithVersion(ctx, MutationParams{Scope: scope, ClientID: clientID, Name: name, TargetFormat: targetFormat, Options: options, Description: description})
}

// Deactivate flips is_active=false on the current active row for (scope,
// clientID, name); no hard DELETE (D-04, mirrors the client key-rotation
// pattern). Returns ErrNotFound if no active row exists.
func (r *Repo) Deactivate(ctx context.Context, scope string, clientID *uuid.UUID, name string) error {
	return r.DeactivateWithVersion(ctx, scope, clientID, name, nil)
}

// List returns presets for (scope, clientID), ordered by name then version
// descending. When includeInactive is false only is_active rows are
// returned. Shaped for reuse by a future MCP list_presets tool (SEED-003) —
// keep this signature stable.
func (r *Repo) List(ctx context.Context, scope string, clientID *uuid.UUID, includeInactive bool) ([]Preset, error) {
	query := `
		SELECT id, name, version, scope, client_id, operation, target_format, options, description, is_active, created_at, updated_at
		FROM presets
		WHERE scope = $1 AND (client_id = $2 OR ($2::uuid IS NULL AND client_id IS NULL))`
	if !includeInactive {
		query += ` AND is_active`
	}
	query += ` ORDER BY name, version DESC`

	rows, err := r.pool.Query(ctx, query, scope, clientID)
	if err != nil {
		return nil, fmt.Errorf("list presets: %w", err)
	}
	defer rows.Close()

	var out []Preset
	for rows.Next() {
		var p Preset
		var targetFormat, description *string
		var optsJSON []byte
		if err := rows.Scan(&p.ID, &p.Name, &p.Version, &p.Scope, &p.ClientID, &p.Operation,
			&targetFormat, &optsJSON, &description, &p.IsActive, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan preset: %w", err)
		}
		p.TargetFormat = deref(targetFormat)
		p.Description = deref(description)
		if err := json.Unmarshal(optsJSON, &p.Options); err != nil {
			return nil, fmt.Errorf("unmarshal preset options: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Get returns the highest-version active row for (scope, clientID, name);
// ErrNotFound if none (including the cross-client case, mirroring Resolve's
// no-leak semantics).
func (r *Repo) Get(ctx context.Context, scope string, clientID *uuid.UUID, name string) (*Preset, error) {
	var p Preset
	var targetFormat, description *string
	var optsJSON []byte
	err := r.pool.QueryRow(ctx, `
		SELECT id, name, version, scope, client_id, operation, target_format, options, description, is_active, created_at, updated_at
		FROM presets
		WHERE scope = $1 AND name = $2 AND is_active
		  AND (client_id = $3 OR ($3::uuid IS NULL AND client_id IS NULL))
		ORDER BY version DESC
		LIMIT 1`,
		scope, name, clientID,
	).Scan(&p.ID, &p.Name, &p.Version, &p.Scope, &p.ClientID, &p.Operation,
		&targetFormat, &optsJSON, &description, &p.IsActive, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get preset %q: %w", name, err)
	}
	p.TargetFormat = deref(targetFormat)
	p.Description = deref(description)
	if err := json.Unmarshal(optsJSON, &p.Options); err != nil {
		return nil, fmt.Errorf("unmarshal preset options: %w", err)
	}
	return &p, nil
}

// ListForClient returns the merged effective view for clientID (D-09/D-10):
// the client's own user-scope rows PLUS every system-scope row whose name is
// NOT shadowed by an active user-scope row of the same name for that client
// -- mirroring Resolve's user-shadows-system precedence, entirely in SQL (no
// post-query Go ownership/shadow branch). includeInactive=false returns
// active-only rows (on both sides of the union); the shadow check itself
// always considers only ACTIVE user rows, since an inactive override must
// not suppress a system preset. Ordered by name, then scope (user before
// system), then version descending.
func (r *Repo) ListForClient(ctx context.Context, clientID *uuid.UUID, includeInactive bool) ([]Preset, error) {
	query := `
		SELECT p.id, p.name, p.version, p.scope, p.client_id, p.operation, p.target_format, p.options, p.description, p.is_active, p.created_at, p.updated_at
		FROM presets p
		WHERE (
			(p.scope = 'user' AND p.client_id = $1)
			OR (p.scope = 'system' AND p.client_id IS NULL
				AND NOT EXISTS (
					SELECT 1 FROM presets u
					WHERE u.scope = 'user' AND u.client_id = $1 AND u.name = p.name AND u.is_active
				))
		)`
	if !includeInactive {
		query += ` AND p.is_active`
	}
	query += ` ORDER BY p.name, (p.scope = 'user') DESC, p.version DESC`

	rows, err := r.pool.Query(ctx, query, clientID)
	if err != nil {
		return nil, fmt.Errorf("list presets for client: %w", err)
	}
	defer rows.Close()

	var out []Preset
	for rows.Next() {
		var p Preset
		var targetFormat, description *string
		var optsJSON []byte
		if err := rows.Scan(&p.ID, &p.Name, &p.Version, &p.Scope, &p.ClientID, &p.Operation,
			&targetFormat, &optsJSON, &description, &p.IsActive, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan preset: %w", err)
		}
		p.TargetFormat = deref(targetFormat)
		p.Description = deref(description)
		if err := json.Unmarshal(optsJSON, &p.Options); err != nil {
			return nil, fmt.Errorf("unmarshal preset options: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetForClient returns the single effective active preset for name applying
// the same shadow precedence as Resolve/ListForClient (user version wins
// over a same-name system preset), but returns the FULL column set (D-09)
// so the REST DTO has description/is_active/timestamps. ErrNotFound when
// neither a user nor a system row exists (or the only match is inactive).
func (r *Repo) GetForClient(ctx context.Context, clientID *uuid.UUID, name string) (*Preset, error) {
	var p Preset
	var targetFormat, description *string
	var optsJSON []byte
	err := r.pool.QueryRow(ctx, `
		SELECT id, name, version, scope, client_id, operation, target_format, options, description, is_active, created_at, updated_at
		FROM presets
		WHERE name = $2 AND is_active AND operation IN ('convert','render','sanitize','storyboard','pdf')
		  AND ((scope='system' AND client_id IS NULL) OR (scope='user' AND client_id = $1))
		ORDER BY (scope='user') DESC, version DESC
		LIMIT 1`,
		clientID, name,
	).Scan(&p.ID, &p.Name, &p.Version, &p.Scope, &p.ClientID, &p.Operation,
		&targetFormat, &optsJSON, &description, &p.IsActive, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get preset for client %q: %w", name, err)
	}
	p.TargetFormat = deref(targetFormat)
	p.Description = deref(description)
	if err := json.Unmarshal(optsJSON, &p.Options); err != nil {
		return nil, fmt.Errorf("unmarshal preset options: %w", err)
	}
	return &p, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
