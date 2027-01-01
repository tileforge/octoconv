package api

import (
	"context"
	"errors"
	"io"
	"path"
	"strings"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/storage"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func (s *Server) pollFingerprint(ctx context.Context, lib library.Library, id uuid.UUID) ([]byte, int) {
	job, err := s.terminalJob(ctx, id, lib.Client)
	switch {
	case errors.Is(err, jobs.ErrNotFound):
		return nil, searchTerminal
	case err != nil:
		return nil, searchRetry
	case job == nil:
		return nil, searchPoll
	case job.Status != jobs.StatusDone || job.Operation != workerproto.FingerprintOperation ||
		job.SourceFormat != "step" || job.TargetFormat != "json" || job.Engine != "cad":
		return nil, searchTerminal
	}
	outputs, err := s.repo.Outputs(ctx, id)
	if err != nil {
		return nil, searchRetry
	}
	if len(outputs) != 1 {
		return nil, searchTerminal
	}
	o := outputs[0]
	if o.Role != jobs.OutputRolePrimary || o.Ordinal != 0 || o.Format != "json" || o.SizeBytes <= 0 ||
		o.SizeBytes > workerproto.MaxFingerprintOutput || !strings.HasPrefix(o.ObjectKey, "results/"+id.String()+"/accepted/") ||
		path.Clean(o.ObjectKey) != o.ObjectKey {
		return nil, searchTerminal
	}
	r, err := lib.Store.Download(ctx, o.ObjectKey)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, searchTerminal
	}
	if err != nil {
		return nil, searchRetry
	}
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(repeatContextReader{ctx, r}, workerproto.MaxFingerprintOutput+1))
	if err != nil {
		return nil, searchRetry
	}
	if _, err := workerproto.ParseFingerprint(raw); err != nil || int64(len(raw)) != o.SizeBytes {
		return nil, searchTerminal
	}
	return raw, 0
}
