package workerproto

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tileforge/octoconv/internal/storage"
)

const maxPreviewBytes = 180 << 10

type previewRequest struct {
	ProtocolVersion json.Number     `json:"protocol_version"`
	PNG             []byte          `json:"png"`
	Extensions      json.RawMessage `json:"extensions,omitempty"`
}

type previewUploader interface {
	Upload(context.Context, string, io.Reader, int64, string) error
}

func previewSize(data []byte) int {
	if len(data) > maxPreviewBytes {
		return 0
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != cfg.Height || cfg.Width < 256 || cfg.Width > 512 {
		return 0
	}
	r := bytes.NewReader(data)
	if _, err = png.Decode(r); err != nil || r.Len() != 0 {
		return 0
	}
	return cfg.Width
}

// The worker only sends a bounded PNG. It cannot choose a job, storage
// key, client URL or expiry. No draft enters the complete transaction.
func (h *Handler) handleCADPreview(w http.ResponseWriter, r *http.Request) {
	sess, id, raw, ok := h.readAttemptBody(w, r)
	if !ok {
		return
	}
	var req previewRequest
	if !decodeRaw(w, raw, &req) || !protocolFields(w, req.ProtocolVersion, req.Extensions) {
		return
	}
	size := previewSize(req.PNG)
	if size == 0 {
		writeCode(w, http.StatusBadRequest, "invalid_message")
		return
	}
	uploader, ok := h.store.(previewUploader)
	if !ok {
		writeCode(w, http.StatusServiceUnavailable, "artifact_rejected")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	tag, err := h.repo.pool.Exec(ctx, `
        INSERT INTO cad_preview_drafts (attempt_id, job_id)
        SELECT h.id, h.job_id FROM worker_slot_holds h JOIN jobs j ON j.id = h.job_id
        WHERE h.id = $1 AND h.session_id = $2 AND h.state = 'active' AND h.released_at IS NULL
          AND h.lease_expires_at > now() AND h.attempt_deadline > now()
          AND h.capability_id = 'octoconv.render.cad' AND h.capability_version = 3
          AND j.status = 'active' AND j.engine = 'cad' AND j.operation = 'render'
          AND j.source_format IN ('step','iges','stl') AND j.target_format = 'png'
          AND j.workflow_snapshot_id IS NULL AND j.options @> '{"progressive":true}'::jsonb
        ON CONFLICT (attempt_id) DO NOTHING`, id, sess.ID)
	if err != nil {
		writeCode(w, http.StatusInternalServerError, "invalid_message")
		return
	}
	if tag.RowsAffected() == 0 {
		live, err := h.attemptOpen(ctx, id, sess.ID, true)
		if err != nil {
			writeCode(w, http.StatusInternalServerError, "invalid_message")
			return
		}
		if !live {
			writeCode(w, http.StatusConflict, "attempt_not_active")
			return
		}
		writeCode(w, http.StatusForbidden, "capability_denied")
		return
	}
	if err := uploader.Upload(ctx, storage.CADPreviewKey(id), bytes.NewReader(req.PNG), int64(len(req.PNG)), "image/png"); err != nil {
		writeCode(w, http.StatusServiceUnavailable, "artifact_rejected")
		return
	}
	// Readers also check the live lease so a canceled attempt or a retry
	// cannot publish a previous attempt's draft.
	if _, err := h.repo.pool.Exec(ctx, `UPDATE cad_preview_drafts SET size_px=$2 WHERE attempt_id=$1`, id, size); err != nil {
		writeCode(w, http.StatusInternalServerError, "invalid_message")
		return
	}
	h.writeControl(w, r, sess.ID)
}

func sweepCADPreviews(ctx context.Context, pool *pgxpool.Pool, store objectStore) error {
	if store == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := pool.Query(ctx, `SELECT attempt_id FROM cad_preview_drafts WHERE expires_at<=now() ORDER BY expires_at LIMIT 100`)
	if err != nil {
		return err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := store.Remove(ctx, storage.CADPreviewKey(id)); err != nil {
			continue
		}
		if _, err := pool.Exec(ctx, `DELETE FROM cad_preview_drafts WHERE attempt_id=$1 AND expires_at<=now()`, id); err != nil {
			return err
		}
	}
	return nil
}
