package jobs

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Use the same two states as quota admission and the partial in-flight
// index. Resolve multi-file sizes only for the bounded page.
func readActivePage(ctx context.Context, tx pgx.Tx, id uuid.UUID, f ActiveJobFilter) ([]ActiveJob, error) {
	var afterTime, afterID any
	if f.After != nil {
		afterTime, afterID = f.After.CreatedAt, f.After.ID
	}
	rows, err := tx.Query(ctx, `
  SELECT j.id,j.status,j.operation,j.engine,j.source_format,j.target_format,
         j.created_at,j.started_at,j.progress_pct,j.stage,j.stage_index,j.stage_count,
         COALESCE(j.admitted_input_bytes,
                  (SELECT sum(i.size_bytes) FROM job_inputs i WHERE i.job_id=j.id),0)::text
  FROM jobs j
  WHERE j.client_id=$1 AND j.status IN ('queued','active')
    AND ($2::text='' OR j.status=$2)
    AND ($3::text='' OR j.engine=$3)
    AND ($4::timestamptz IS NULL OR (j.created_at,j.id)>($4,$5::uuid))
  ORDER BY j.created_at,j.id
  LIMIT $6`, id, f.Status, f.Engine, afterTime, afterID, f.Limit+1)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ActiveJob])
}
