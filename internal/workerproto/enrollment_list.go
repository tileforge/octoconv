package workerproto

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tileforge/octoconv/internal/enrollment"
)

func (a *EnrollmentAdmin) Inventory(ctx context.Context, id uuid.UUID) (*enrollment.Inventory, error) {
	var enabled, revoked bool
	err := a.repo.pool.QueryRow(ctx, `SELECT dispatch_enabled,revoked_at IS NOT NULL
  FROM worker_identities WHERE worker_id=$1`, id).Scan(&enabled, &revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, enrollment.ErrDenied
	}
	if err != nil {
		return nil, err
	}
	reply, err := a.control.Exchange(ctx, enrollment.Request{Action: "list", ID: id})
	if err != nil {
		return nil, err
	}
	view := reply.Inventory
	if view == nil || view.ID != id || !hex64.MatchString(reply.Issuer) || !hex64.MatchString(view.Fingerprint) {
		return nil, errors.New("invalid enrollment inventory")
	}
	view.Allowed = view.Allowed && enabled && !revoked
	if len(view.Certificates) == 0 {
		return view, nil
	}
	serials := make([]string, 0, len(view.Certificates))
	for _, cert := range view.Certificates {
		serials = append(serials, cert.Serial)
	}
	rows, err := a.repo.pool.Query(ctx, `
   SELECT item.n,d.serial_decimal IS NOT NULL,
     EXISTS(SELECT 1 FROM worker_sessions s
       WHERE s.worker_id=$1 AND s.issuer_sha256=$2 AND s.cert_serial_decimal=item.serial
         AND s.closed_at IS NULL AND s.expires_at>now()
         AND COALESCE(s.last_heartbeat_at,s.opened_at)>now()-interval '30 seconds')
   FROM unnest($3::text[]) WITH ORDINALITY AS item(serial,n)
   LEFT JOIN worker_certificate_denylist d ON d.issuer_sha256=$2 AND d.serial_decimal=item.serial
   `, id, reply.Issuer, serials)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var index int
		var denied, connected bool
		if err := rows.Scan(&index, &denied, &connected); err != nil {
			return nil, err
		}
		cert := &view.Certificates[index-1]
		cert.Revoked = revoked || denied
		cert.Connected = connected && !cert.Revoked
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return view, nil
}
