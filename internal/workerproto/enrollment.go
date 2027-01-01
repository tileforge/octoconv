package workerproto

import (
	"context"
	"errors"
	"math/big"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/enrollment"
)

type EnrollmentAdmin struct {
	repo    *Repo
	control enrollment.Control
}

func (r *Repo) EnrollmentAdmin(control enrollment.Control) *EnrollmentAdmin {
	return &EnrollmentAdmin{r, control}
}

func (a *EnrollmentAdmin) Issue(ctx context.Context, id uuid.UUID, seconds int) (*enrollment.Invitation, error) {
	if seconds < 1 || seconds > 3600 {
		return nil, enrollment.ErrDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var reply enrollment.Reply
	err := pgx.BeginFunc(ctx, a.repo.pool, func(tx pgx.Tx) error {
		var enabled bool
		err := tx.QueryRow(ctx, `SELECT dispatch_enabled AND revoked_at IS NULL
    FROM worker_identities WHERE worker_id=$1 FOR SHARE`, id).Scan(&enabled)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !enabled {
			return enrollment.ErrDenied
		}
		if err != nil {
			return err
		}
		reply, err = a.control.Exchange(ctx, enrollment.Request{Action: "issue", ID: id, TTL: seconds})
		if err != nil {
			return err
		}
		inv := reply.Ticket
		if inv == nil || inv.ID != id || !hex64.MatchString(reply.Reference) || len(inv.Seed) != 32 || len(inv.CA) == 0 || !inv.Expires.After(time.Now()) {
			return errors.New("invalid invitation response")
		}
		return audit.Record(ctx, tx, audit.Event{Action: "worker.invitation_issued", TargetID: &id,
			Details: audit.Details{InvitationID: reply.Reference, TTLSeconds: seconds}})
	})
	if err != nil {
		// Never release a secret before the journal commits. A lost response
		// can leave an unusable grant, which the issuer expires automatically.
		if hex64.MatchString(reply.Reference) {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer stop()
			_, _ = a.control.Exchange(cleanup, enrollment.Request{Action: "cancel", ID: id, Reference: reply.Reference})
		}
		return nil, err
	}
	return reply.Ticket, nil
}

func (a *EnrollmentAdmin) Cancel(ctx context.Context, id uuid.UUID, ref string) error {
	if !hex64.MatchString(ref) {
		return enrollment.ErrDenied
	}
	// Once the issuer consumes a grant, a browser disconnect must not cancel
	// the audit commit. Bound the entire operation independently.
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	return pgx.BeginFunc(bounded, a.repo.pool, func(tx pgx.Tx) error {
		if err := audit.Record(bounded, tx, audit.Event{Action: "worker.invitation_canceled", TargetID: &id, Details: audit.Details{InvitationID: ref}}); err != nil {
			return err
		}
		_, err := a.control.Exchange(bounded, enrollment.Request{Action: "cancel", ID: id, Reference: ref})
		return err
	})
}

func (a *EnrollmentAdmin) Revoke(ctx context.Context, id uuid.UUID, serial string) error {
	if len(serial) > 40 {
		return enrollment.ErrDenied
	}
	n, ok := new(big.Int).SetString(serial, 10)
	if !ok || n.Sign() <= 0 || n.String() != serial {
		return enrollment.ErrDenied
	}
	// The issuer resolves only archived remote certificates signed by this
	// installation and belonging to this role. Never accept a browser issuer ID.
	reply, err := a.control.Exchange(ctx, enrollment.Request{Action: "lookup", ID: id, Serial: serial})
	if err != nil {
		return err
	}
	if !hex64.MatchString(reply.Issuer) {
		return errors.New("invalid issuer response")
	}
	return a.repo.DenylistSerial(ctx, id, n, reply.Issuer)
}
