package api

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
)

type cadPreviewReader interface {
	CurrentCADPreview(context.Context, uuid.UUID, uuid.UUID, int) (*jobs.CADPreview, error)
}

func wantsCADPreview(job *jobs.Job) bool {
	return job.Engine == convert.EngineCAD && job.Operation == convert.OperationRender && job.Opts["progressive"] == true
}

// A slow or unavailable preview store must not close the progress stream.
// Report each attempt at most once per connection, even across stage changes.
func (s *Server) emitCADPreview(ctx context.Context, rc *http.ResponseController, w http.ResponseWriter, job *jobs.Job, sent *int) error {
	if job.Status != jobs.StatusActive || job.Attempts <= *sent || !wantsCADPreview(job) {
		return nil
	}
	// Admission and tessellation can take minutes on a large STEP. No
	// draft can exist before the worker announces the render stage.
	if job.Stage == nil || (*job.Stage != "render" && *job.Stage != "judge") {
		return nil
	}
	reader, ok := s.repo.(cadPreviewReader)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	p, err := reader.CurrentCADPreview(ctx, job.ID, job.ClientID, job.Attempts)
	if err != nil || p == nil {
		return nil
	}
	policy, err := s.serverPolicy(ctx)
	if err != nil {
		return nil
	}
	now := time.Now()
	ttl := min(p.ExpiresAt.Sub(now), s.linkLifetime(policy)).Truncate(time.Second)
	if ttl < time.Second {
		return nil
	}
	link, err := s.storage.PresignGet(ctx, storage.CADPreviewKey(p.AttemptID), ttl)
	if err != nil || link == "" {
		return nil
	}
	// The storage signer encodes its start time in whole seconds.
	expires := now.Truncate(time.Second).Add(ttl).UTC()
	if !time.Now().Before(expires) {
		return nil
	}
	*sent = job.Attempts
	return writeFrame(rc, w, "preview_ready", map[string]any{
		"event": "preview_ready", "quality": "draft", "final": false, "width": p.Size, "height": p.Size,
		"url": link, "expires_at": expires, "attempt": job.Attempts,
	})
}
