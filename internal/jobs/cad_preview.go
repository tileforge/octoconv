package jobs

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// CADPreview describes a published draft for the current attempt only.
type CADPreview struct {
	AttemptID uuid.UUID
	Size      int
	ExpiresAt time.Time
}

func (r *Repo) CurrentCADPreview(ctx context.Context, jobID, clientID uuid.UUID, attempt int) (*CADPreview, error) {
	var p CADPreview
	err := r.pool.QueryRow(ctx, `
        SELECT p.attempt_id, p.size_px, p.expires_at
        FROM cad_preview_drafts p
        JOIN worker_slot_holds h ON h.id = p.attempt_id AND h.job_id = p.job_id
        JOIN jobs j ON j.id = p.job_id
        WHERE p.job_id = $1 AND j.client_id = $2 AND j.attempts = $3
          AND j.status = 'active' AND h.state = 'active' AND h.released_at IS NULL
          AND h.lease_expires_at > now() AND h.attempt_deadline > now()
          AND p.size_px IS NOT NULL AND p.expires_at > now() + interval '1 second'`,
		jobID, clientID, attempt).Scan(&p.AttemptID, &p.Size, &p.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}
