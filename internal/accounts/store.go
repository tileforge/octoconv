// Package accounts manages personal workspace logins. Integration keys never
// pass through this store and workspace sessions cannot be used as keys.
package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/argon2"
)

const (
	Admin    = "admin"
	Operator = "operator"
	Member   = "member"
	Viewer   = "viewer"
)

var (
	ErrInvalid   = errors.New("invalid workspace account")
	ErrDenied    = errors.New("workspace access denied")
	ErrMissing   = errors.New("workspace user unavailable")
	ErrConflict  = errors.New("login taken or stale revision")
	ErrBusy      = errors.New("password checks busy")
	loginPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{2,63}$`)
)

type User struct {
	ID         uuid.UUID `json:"id"`
	Login      string    `json:"login"`
	ClientID   uuid.UUID `json:"client_id"`
	ClientName string    `json:"client_name"`
	Role       string    `json:"role"`
	Enabled    bool      `json:"enabled"`
	Revision   uuid.UUID `json:"revision"`
}
type Session struct {
	User
	SessionID uuid.UUID `json:"session_id"`
	Expires   time.Time `json:"expires_at"`
}
type Actor struct {
	SessionID uuid.UUID
	ClientID  uuid.UUID
	UserID    uuid.UUID
}
type Store struct {
	pool      *pgxpool.Pool
	operators map[uuid.UUID]struct{}
	checks    chan struct{}
}

func New(pool *pgxpool.Pool, operators map[uuid.UUID]struct{}) *Store {
	return &Store{pool: pool, operators: operators, checks: make(chan struct{}, 2)}
}

func (s *Store) validRole(role string, id uuid.UUID) bool {
	switch role {
	case Member, Viewer:
		return true
	case Admin, Operator:
		_, ok := s.operators[id]
		return ok
	default:
		return false
	}
}

// Argon2id v1 parameters apply to all rows in this schema. Never hold a
// database connection during hashing. Bound concurrent memory on each Core.
func (s *Store) derive(password string, salt []byte) ([]byte, error) {
	select {
	case s.checks <- struct{}{}:
		defer func() { <-s.checks }()
	default:
		return nil, ErrBusy
	}
	return argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, 32), nil
}
func (s *Store) password(password string) ([]byte, []byte, error) {
	if len(password) > 512 || utf8.RuneCountInString(password) < 15 || strings.TrimSpace(password) == "" {
		return nil, nil, ErrInvalid
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	hash, err := s.derive(password, salt)
	return salt, hash, err
}

const fields = `u.id,u.login,u.client_id,c.name,u.role,u.enabled,u.revision`

func (s *Store) verify(ctx context.Context, login, password string) (User, error) {
	login = strings.ToLower(strings.TrimSpace(login))
	var u User
	var salt, expected []byte
	err := s.pool.QueryRow(ctx, `SELECT `+fields+`,u.salt,u.password_hash FROM workspace_users u
   JOIN clients c ON c.id=u.client_id WHERE u.login=$1 AND u.enabled AND c.disabled_at IS NULL`, login).
		Scan(&u.ID, &u.Login, &u.ClientID, &u.ClientName, &u.Role, &u.Enabled, &u.Revision, &salt, &expected)
	if errors.Is(err, pgx.ErrNoRows) {
		salt = make([]byte, 16)
		expected = make([]byte, 32)
	} else if err != nil {
		return User{}, err
	}
	hash, err := s.derive(password, salt)
	if err != nil {
		return User{}, err
	}
	if subtle.ConstantTimeCompare(hash, expected) != 1 || u.ID == uuid.Nil || !s.validRole(u.Role, u.ClientID) {
		return User{}, ErrDenied
	}
	return u, nil
}

func (s *Store) Login(ctx context.Context, login, password, previous string) (Session, string, error) {
	u, err := s.verify(ctx, login, password)
	if err != nil {
		return Session{}, "", err
	}
	raw := make([]byte, 32)
	rand.Read(raw)
	token := base64.RawURLEncoding.EncodeToString(raw)
	digest := sha256.Sum256([]byte(token))
	session := Session{User: u}
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Re-check the revision after hashing. A concurrent password reset,
		// role change or suspension cannot resurrect an old session.
		var active bool
		var epoch int64
		err := tx.QueryRow(ctx, `SELECT disabled_at IS NULL,workspace_epoch FROM clients WHERE id=$1 FOR SHARE`, u.ClientID).Scan(&active, &epoch)
		if err != nil {
			return err
		}
		if !active {
			return ErrDenied
		}
		err = tx.QueryRow(ctx, `SELECT enabled FROM workspace_users WHERE id=$1 AND revision=$2 FOR UPDATE`, u.ID, u.Revision).Scan(&active)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrDenied
		}
		if err != nil {
			return err
		}
		if !active {
			return ErrDenied
		}
		if previous != "" {
			old := sha256.Sum256([]byte(previous))
			if _, err = tx.Exec(ctx, `DELETE FROM workspace_sessions WHERE token_hash=$1`, old[:]); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `DELETE FROM workspace_sessions WHERE user_id=$1 AND
     (expires_at<=now() OR id IN (SELECT id FROM workspace_sessions WHERE user_id=$1 ORDER BY expires_at DESC,id OFFSET 7))`, u.ID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO workspace_sessions(user_id,token_hash,client_epoch,user_revision) VALUES($1,$2,$3,$4) RETURNING id,expires_at`, u.ID, digest[:], epoch, u.Revision).Scan(&session.SessionID, &session.Expires)
	})
	if err != nil {
		return Session{}, "", err
	}
	return session, token, nil
}

func (s *Store) Resolve(ctx context.Context, id uuid.UUID, token string) (Session, error) {
	if id == uuid.Nil || len(token) != 43 {
		return Session{}, ErrDenied
	}
	hash := sha256.Sum256([]byte(token))
	var v Session
	err := s.pool.QueryRow(ctx, `SELECT `+fields+`,s.id,s.expires_at FROM workspace_sessions s
 JOIN workspace_users u ON u.id=s.user_id JOIN clients c ON c.id=u.client_id
 WHERE s.id=$1 AND s.token_hash=$2 AND s.expires_at>now() AND u.enabled AND c.disabled_at IS NULL
 AND s.client_epoch=c.workspace_epoch AND s.user_revision=u.revision`, id, hash[:]).
		Scan(&v.ID, &v.Login, &v.ClientID, &v.ClientName, &v.Role, &v.Enabled, &v.Revision, &v.SessionID, &v.Expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrDenied
	}
	if err != nil {
		return Session{}, err
	}
	if !s.validRole(v.Role, v.ClientID) {
		return Session{}, ErrDenied
	}
	return v, nil
}

func (s *Store) Logout(ctx context.Context, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM workspace_sessions WHERE id=$1`, id)
	return err
}

func record(ctx context.Context, tx pgx.Tx, actor Actor, u User, action string) error {
	_, err := tx.Exec(ctx, `INSERT INTO workspace_user_events(actor_client,actor_user,target_user,action,role,enabled)
 VALUES($1,NULLIF($2::uuid,'00000000-0000-0000-0000-000000000000'),$3,$4,$5,$6)`, actor.ClientID, actor.UserID, u.ID, action, u.Role, u.Enabled)
	return err
}

func (s *Store) List(ctx context.Context, actor Actor) ([]User, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+fields+` FROM workspace_users u JOIN clients c ON c.id=u.client_id
 WHERE c.id=$1 OR NOT c.operator_protected ORDER BY u.login`, actor.ClientID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[User])
}

// Management of protected clients is restricted to their own administrator.
// A user cannot switch clients. Disable the account to remove access.
func (s *Store) authorize(ctx context.Context, tx pgx.Tx, actor Actor, id uuid.UUID) error {
	if _, ok := s.operators[actor.ClientID]; !ok {
		return ErrMissing
	}
	if _, protected := s.operators[id]; protected && id != actor.ClientID {
		return ErrMissing
	}
	if err := checkActor(ctx, tx, actor, true); err != nil {
		return err
	}
	var protected, disabled bool
	err := tx.QueryRow(ctx, `SELECT operator_protected, disabled_at IS NOT NULL FROM clients WHERE id=$1 FOR SHARE`, id).Scan(&protected, &disabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMissing
	}
	if err != nil {
		return err
	}
	if _, configured := s.operators[id]; (protected || configured) && id != actor.ClientID {
		return ErrMissing
	}
	if disabled {
		return ErrConflict
	}
	return nil
}

func (s *Store) Create(ctx context.Context, actor Actor, client uuid.UUID, login, role, password string) error {
	login = strings.ToLower(strings.TrimSpace(login))
	if !loginPattern.MatchString(login) || !s.validRole(role, client) {
		return ErrInvalid
	}
	salt, hash, err := s.password(password)
	if err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := s.authorize(ctx, tx, actor, client); err != nil {
			return err
		}
		return insertUser(ctx, tx, actor, client, login, role, salt, hash)
	})
}

func insertUser(ctx context.Context, tx pgx.Tx, actor Actor, client uuid.UUID, login, role string, salt, hash []byte) error {
	user := User{Role: role, Enabled: true}
	err := tx.QueryRow(ctx, `INSERT INTO workspace_users(client_id,login,role,salt,password_hash)
 VALUES($1,$2,$3,$4,$5) RETURNING id`, client, login, role, salt, hash).Scan(&user.ID)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	return record(ctx, tx, actor, user, "created")
}

func (s *Store) Access(ctx context.Context, actor Actor, id, revision uuid.UUID, role string, enabled bool) error {
	if actor.UserID == id {
		return ErrConflict
	}
	return s.change(ctx, actor, id, revision, "access", func(tx pgx.Tx, u *User) error {
		if !s.validRole(role, u.ClientID) {
			return ErrInvalid
		}
		u.Role = role
		u.Enabled = enabled
		result, err := tx.Exec(ctx, `UPDATE workspace_users SET role=$2,enabled=$3,revision=gen_random_uuid()
 WHERE id=$1 AND (NOT $3 OR password_hash IS NOT NULL)`, id, role, enabled)
		if err == nil && result.RowsAffected() != 1 {
			return ErrConflict
		}
		return err
	})
}

func (s *Store) Reset(ctx context.Context, actor Actor, id, revision uuid.UUID, password string) error {
	if actor.UserID == id {
		return ErrConflict
	}
	return s.replacePassword(ctx, actor, id, revision, "reset", password)
}

func (s *Store) ChangePassword(ctx context.Context, session Session, current, password string) error {
	u, err := s.verify(ctx, session.Login, current)
	if err != nil {
		return err
	}
	if u.ID != session.ID || u.Revision != session.Revision {
		return ErrConflict
	}
	return s.replacePassword(ctx, Actor{ClientID: u.ClientID, UserID: u.ID, SessionID: session.SessionID}, u.ID, u.Revision, "password", password)
}

func (s *Store) replacePassword(ctx context.Context, actor Actor, id, revision uuid.UUID, action, password string) error {
	salt, hash, err := s.password(password)
	if err != nil {
		return err
	}
	return s.change(ctx, actor, id, revision, action, func(tx pgx.Tx, u *User) error {
		_, err := tx.Exec(ctx, `UPDATE workspace_users SET salt=$2,password_hash=$3,revision=gen_random_uuid() WHERE id=$1`, id, salt, hash)
		return err
	})
}

func (s *Store) change(ctx context.Context, actor Actor, id, revision uuid.UUID, action string, modify func(pgx.Tx, *User) error) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var u User
		err := tx.QueryRow(ctx, `SELECT client_id FROM workspace_users WHERE id=$1`, id).Scan(&u.ClientID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMissing
		}
		if err != nil {
			return err
		}
		if action != "password" {
			if err = s.authorize(ctx, tx, actor, u.ClientID); err != nil {
				return err
			}
		} else {
			if actor.UserID != id || actor.ClientID != u.ClientID {
				return ErrMissing
			}
			if err = checkActor(ctx, tx, actor, false); err != nil {
				return err
			}
		}
		u.ID = id
		err = tx.QueryRow(ctx, `SELECT role,enabled FROM workspace_users WHERE id=$1 AND revision=$2 FOR UPDATE`, id, revision).Scan(&u.Role, &u.Enabled)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if err = modify(tx, &u); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM workspace_sessions WHERE user_id=$1`, id); err != nil {
			return err
		}
		return record(ctx, tx, actor, u, action)
	})
}
