package antivirus

import (
	"context"
	"github.com/google/uuid"
	"time"
)

func (q *Queue) RunCleanup(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		bounded, cancel := context.WithTimeout(ctx, 25*time.Second)
		q.clean(bounded)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (q *Queue) clean(ctx context.Context) {
	rows, err := q.pool.Query(ctx, `UPDATE antivirus_reports SET remove_after=now()+interval '1 minute'
  WHERE id IN (SELECT id FROM antivirus_reports WHERE removed_at IS NULL AND remove_after<now()
    ORDER BY remove_after LIMIT 100 FOR UPDATE SKIP LOCKED) RETURNING id`)
	if err != nil {
		return
	}
	ids := []uuid.UUID{}
	for rows.Next() {
		var id uuid.UUID
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		if q.store.Remove(ctx, stageKey(id)) == nil {
			_, _ = q.pool.Exec(ctx, "UPDATE antivirus_reports SET removed_at=now() WHERE id=$1", id)
		}
	}
	_, _ = q.pool.Exec(ctx, `DELETE FROM antivirus_reports WHERE id IN
   (SELECT id FROM antivirus_reports WHERE removed_at IS NOT NULL AND created_at<now()-interval '7 days'
    ORDER BY created_at LIMIT 500)`)
}
