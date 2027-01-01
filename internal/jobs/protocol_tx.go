package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ProtocolTx keeps terminal observations local to the transaction that owns
// the job lock. A transaction can finish several jobs during a revocation.
type ProtocolTx struct {
	pgx.Tx
	finished []protocolOutcome
}

type protocolOutcome struct {
	client  *uuid.UUID
	engine  string
	status  string
	elapsed time.Duration
}

// SetProtocolObserver sets the process-local metrics sink before serving
// requests. Transactional usage accounting remains independent of this sink.
func (r *Repo) SetProtocolObserver(fn func(*uuid.UUID, string, string, time.Duration)) {
	r.protocolObserver = fn
}

// WithProtocolTx publishes outcomes only after the outer commit succeeds.
// Replays and intermediate steps never perform a terminal transition.
func (r *Repo) WithProtocolTx(ctx context.Context, fn func(*ProtocolTx) error) error {
	var tx ProtocolTx
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(db pgx.Tx) error {
		tx.Tx = db
		return fn(&tx)
	})
	if err == nil && r.protocolObserver != nil {
		for _, o := range tx.finished {
			r.protocolObserver(o.client, o.engine, o.status, o.elapsed)
		}
	}
	return err
}

// Both finished_at and now() use PostgreSQL's transaction timestamp.
// Never-started jobs and transactions that waited for a newer lock report zero.
func lockProtocolOutcome(ctx context.Context, tx *ProtocolTx, id uuid.UUID, target string) (string, protocolOutcome, error) {
	var from string
	var micros int64
	o := protocolOutcome{status: target}
	err := tx.QueryRow(ctx, `SELECT status, client_id, engine,
		GREATEST(0, EXTRACT(EPOCH FROM (now() - started_at)) * 1000000)::bigint
		FROM jobs WHERE id = $1 FOR UPDATE`, id).Scan(&from, &o.client, &o.engine, &micros)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", o, ErrNotFound
	}
	if err != nil {
		return "", o, fmt.Errorf("lock job: %w", err)
	}
	o.elapsed = time.Duration(micros) * time.Microsecond
	return from, o, nil
}
