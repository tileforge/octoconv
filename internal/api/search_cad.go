package api

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/search"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func (s *Server) searchCAD(ctx context.Context, lib library.Library, engine string, out *search.Completion) {
	out.RetrySeconds = searchRetry
	enabled, err := s.search.enabled(ctx, lib.Client)
	if err != nil || !enabled {
		return
	}
	if out.JobID != nil {
		out.Fingerprint, out.RetrySeconds = s.pollFingerprint(ctx, lib, *out.JobID)
		if out.RetrySeconds <= 0 {
			out.JobID = nil
		}
		return
	}
	reply := &admissionReply{header: make(http.Header)}
	if !acquireRepeat(reply) {
		return
	}
	defer func() { <-repeatSlots }()
	ctx = auth.WithClient(ctx, &clients.Client{ID: lib.Client})
	ctx = withFingerprintAdmission(ctx)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/jobs", nil)
	if err != nil {
		return
	}
	source, ok := s.loadLibrarySource(reply, r, out.ID)
	if !ok || source.version != out.Version || source.job.SourceFormat != "step" {
		return
	}
	limit, ok := s.jobAdmission(reply, ctx)
	if !ok {
		return
	}
	var accepted admittedJob
	s.admitStored(reply, r, &accepted, source, engine, limit, workerproto.FingerprintOperation, "json", nil, nil)
	if accepted.id != uuid.Nil {
		out.JobID = &accepted.id
		out.RetrySeconds = searchPoll
	} else if reply.status >= 400 && reply.status < 500 && reply.status != 429 && reply.status != 408 {
		out.RetrySeconds = searchTerminal
	}
}
