// Package notifications manages the operator inbox. It never stores request
// bodies, filenames, signed links, stack traces or worker credentials.
package notifications

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/backups"
)

type Store struct {
	backup    func() backups.Snapshot
	hook      *Webhook
	offline   func(engine, capability string)
	pool      *pgxpool.Pool
	operators map[uuid.UUID]struct{}
}

// SetOfflineObserver registers a callback for newly opened incidents.
// Configure it before the scanner starts.
func (s *Store) SetOfflineObserver(fn func(engine, capability string)) { s.offline = fn }

func New(pool *pgxpool.Pool, operators map[uuid.UUID]struct{}) *Store {
	return &Store{pool: pool, operators: operators}
}

var (
	ErrChanged = errors.New("notification changed")
	ErrInvalid = errors.New("invalid notification settings")
)

type Rules struct {
	Revision    uuid.UUID `json:"revision"`
	Offline     int       `json:"offline_minutes"`
	Queue       int       `json:"queue_minutes"`
	Errors      int       `json:"error_percent"`
	CPU         int       `json:"cpu_percent"`
	Certificate int       `json:"certificate_days"`
	Storage     int       `json:"storage_minutes"`
}

const ruleSQL = `SELECT revision,offline_minutes,queue_minutes,error_percent,cpu_percent,
 certificate_days,storage_minutes FROM notification_rules WHERE singleton`

func scanRules(row pgx.Row) (Rules, error) {
	var r Rules
	err := row.Scan(&r.Revision, &r.Offline, &r.Queue, &r.Errors, &r.CPU, &r.Certificate, &r.Storage)
	return r, err
}

func (s *Store) Rules(ctx context.Context) (Rules, error) {
	return scanRules(s.pool.QueryRow(ctx, ruleSQL))
}

func (s *Store) Save(ctx context.Context, r Rules) (Rules, error) {
	if r.Revision == uuid.Nil || min(r.Offline, r.Queue, r.Errors, r.CPU, r.Certificate, r.Storage) < 0 ||
		max(r.Queue, r.Offline, r.Storage) > 1440 || r.Errors > 100 || r.CPU > 10000 || r.Certificate > 365 {
		return Rules{}, ErrInvalid
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := scanRules(tx.QueryRow(ctx, ruleSQL+" FOR UPDATE"))
		if err != nil {
			return err
		}
		if old.Revision != r.Revision {
			return ErrChanged
		}
		if r == old {
			return nil
		}
		var changes []audit.Change
		add := func(k string, a, b int) {
			if a != b {
				x, y := strconv.Itoa(a), strconv.Itoa(b)
				changes = append(changes, audit.Change{Field: k, Before: &x, After: &y})
			}
		}
		add("offline_minutes", old.Offline, r.Offline)
		add("queue_minutes", old.Queue, r.Queue)
		add("error_percent", old.Errors, r.Errors)
		add("cpu_percent", old.CPU, r.CPU)
		add("certificate_days", old.Certificate, r.Certificate)
		add("storage_minutes", old.Storage, r.Storage)
		err = tx.QueryRow(ctx, `UPDATE notification_rules SET revision=gen_random_uuid(),checked_at=NULL,
    offline_minutes=$1,queue_minutes=$2,error_percent=$3,cpu_percent=$4,certificate_days=$5,storage_minutes=$6
    WHERE singleton RETURNING revision`, r.Offline, r.Queue, r.Errors, r.CPU, r.Certificate, r.Storage).Scan(&r.Revision)
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Event{Action: "notifications.rules", Name: "OctoConv", Details: audit.Details{Changes: changes}})
	})
	return r, err
}

type Sample struct {
	Ready    int        `json:"ready"`
	Queued   int        `json:"queued"`
	Oldest   *time.Time `json:"oldest"`
	Failed   int        `json:"failed"`
	Finished int        `json:"finished"`
	CPU      *float64   `json:"cpu_percent"`
	Expires  *time.Time `json:"expires"`
}

type Incident struct {
	Assignment   uuid.UUID  `json:"assignment"`
	Claimable    bool       `json:"claimable"`
	ID           uuid.UUID  `json:"id"`
	Version      string     `json:"version"`
	Worker       uuid.UUID  `json:"worker_id"`
	Capability   string     `json:"capability"`
	Engine       string     `json:"engine"`
	Kind         string     `json:"kind"`
	Source       string     `json:"source"`
	Threshold    int        `json:"threshold"`
	Started      time.Time  `json:"started_at"`
	Opened       time.Time  `json:"opened_at"`
	Changed      time.Time  `json:"changed_at"`
	Closed       *time.Time `json:"closed_at"`
	Reason       string     `json:"reason"`
	Initial      Sample     `json:"initial"`
	Sample       Sample     `json:"sample"`
	Acknowledged *time.Time `json:"acknowledged_at"`
	Owner        string     `json:"owner"`
	Mine         bool       `json:"mine"`
	Read         bool       `json:"read"`
}

type Filter struct {
	State, Source string
	Before        int64
	Limit         int
}

type Page struct {
	Snapshot time.Time  `json:"snapshot_at"`
	Checked  *time.Time `json:"checked_at"`
	All      int        `json:"total"`
	Active   int        `json:"active"`
	Unread   int        `json:"unread"`
	Latest   string     `json:"latest"`
	Next     *string    `json:"next_cursor"`
	Items    []Incident `json:"items"`
}

const inbox = ` FROM notification_incidents i
 LEFT JOIN notification_reads r ON r.incident_id=i.id AND r.client_id=$1
 WHERE i.version IS NOT NULL`

func (s *Store) List(ctx context.Context, actor uuid.UUID, f Filter) (Page, error) {
	var p Page
	if actor == uuid.Nil || f.Limit < 1 || f.Limit > 50 {
		return p, ErrInvalid
	}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT now(),(SELECT checked_at FROM notification_rules WHERE singleton),
   count(*),count(*) FILTER(WHERE i.closed_at IS NULL),
   count(*) FILTER(WHERE r.version IS DISTINCT FROM i.version),coalesce(max(i.version),0)::text`+inbox, actor).
			Scan(&p.Snapshot, &p.Checked, &p.All, &p.Active, &p.Unread, &p.Latest)
		if err != nil {
			return err
		}
		ids := make([]uuid.UUID, 0, len(s.operators))
		for id := range s.operators {
			ids = append(ids, id)
		}
		rows, err := tx.Query(ctx, `SELECT i.assignment,
          i.closed_at IS NULL AND (i.acknowledged_by IS NULL OR NOT (i.acknowledged_by=ANY($6::uuid[]))),
          i.id,i.version::text,i.worker_id,i.capability,i.engine,i.kind,i.source,i.threshold,
   i.started_at,i.opened_at,i.changed_at,i.closed_at,i.reason,i.initial,i.sample,i.acknowledged_at,
   COALESCE((SELECT name FROM clients WHERE id=i.acknowledged_by),''),
   COALESCE(i.acknowledged_by=$1,false),r.version IS NOT DISTINCT FROM i.version`+inbox+`
   AND ($2::text='' OR i.source=$2) AND ($3::bigint=0 OR i.version<$3)
   AND ($4::text='' OR ($4='unread' AND r.version IS DISTINCT FROM i.version)
    OR ($4='active' AND i.closed_at IS NULL) OR ($4='closed' AND i.closed_at IS NOT NULL))
   ORDER BY i.version DESC LIMIT $5`, actor, f.Source, f.Before, f.State, f.Limit+1, ids)
		if err != nil {
			return err
		}
		p.Items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Incident])
		return err
	})
	if err == nil && len(p.Items) > f.Limit {
		p.Items = p.Items[:f.Limit]
		token := p.Items[f.Limit-1].Version
		p.Next = &token
	}
	return p, err
}

func (s *Store) ReadAll(ctx context.Context, actor uuid.UUID, through int64) error {
	if actor == uuid.Nil || through <= 0 {
		return ErrInvalid
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO notification_reads(incident_id,client_id,version)
    SELECT id,$1,version FROM notification_incidents WHERE version<=$2 ORDER BY id
    ON CONFLICT(incident_id,client_id) DO UPDATE SET version=excluded.version
    WHERE notification_reads.version<excluded.version`, actor, through)
	return err
}

func (s *Store) Act(ctx context.Context, actor, id uuid.UUID, version int64, action string, assignment uuid.UUID) error {
	if actor == uuid.Nil || id == uuid.Nil || version <= 0 {
		return ErrInvalid
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var open bool
		var owner *uuid.UUID
		var generation uuid.UUID
		err := tx.QueryRow(ctx, `SELECT closed_at IS NULL,acknowledged_by,assignment FROM notification_incidents
        WHERE id=$1 AND version=$2 FOR UPDATE`, id, version).Scan(&open, &owner, &generation)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrChanged
		}
		if err != nil {
			return err
		}
		switch action {
		case "unread":
			_, err = tx.Exec(ctx, `DELETE FROM notification_reads WHERE incident_id=$1 AND client_id=$2`, id, actor)
			return err
		case "claim", "release":
			if !open || generation != assignment {
				return ErrChanged
			}
			if action == "release" && (owner == nil || *owner != actor) {
				return ErrChanged
			}
			if action == "claim" && owner != nil {
				if _, active := s.operators[*owner]; active {
					return ErrChanged
				}
			}
			_, err = tx.Exec(ctx, `UPDATE notification_incidents SET assignment=gen_random_uuid(),
              acknowledged_by=CASE WHEN $3 THEN $2::uuid END,acknowledged_at=CASE WHEN $3 THEN clock_timestamp() END WHERE id=$1`, id, actor, action == "claim")
			if err != nil {
				return err
			}
			name := "notifications.claimed"
			if action == "release" {
				name = "notifications.released"
			}
			if err = audit.Record(ctx, tx, audit.Event{Action: name, TargetID: &id}); err != nil {
				return err
			}
		case "read":
		default:
			return ErrInvalid
		}
		_, err = tx.Exec(ctx, `INSERT INTO notification_reads(incident_id,client_id,version)
     VALUES($1,$2,$3) ON CONFLICT(incident_id,client_id) DO UPDATE SET version=excluded.version`, id, actor, version)
		return err
	})
}
