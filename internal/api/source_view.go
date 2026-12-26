package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/jobs"
)

const maxViewSourceBytes = 64 << 20

var sourceViewSlots = make(chan struct{}, 4)

func (s *Server) sourceViewAllowed(r *http.Request) bool {
	session, _ := sessionOf(r)
	_, inputs := s.repo.(archiveInputs)
	_, objects := s.storage.(repeatStorage)
	return session.Role != accounts.Viewer && inputs && objects
}

// Only serve the retained primary input to its owner. No caller-supplied
// filename, path or storage URL is used to locate the object.
func (s *Server) handleViewSource(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	missing := func() { writeError(w, http.StatusNotFound, errcode.NotFound, "source not available") }
	if !s.sourceViewAllowed(r) {
		missing()
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, 400, errcode.InvalidRequest, "invalid job id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	client, _ := auth.ClientFromContext(ctx)
	job, err := s.repo.Get(ctx, id)
	if errors.Is(err, jobs.ErrNotFound) || (err == nil && (job == nil || job.ClientID != client.ID)) {
		missing()
		return
	}
	if err != nil {
		writeError(w, 500, errcode.InternalError, "failed to load job")
		return
	}
	switch job.SourceFormat {
	case "jpg", "jpeg", "png", "webp", "gif", "bmp", "avif", "pdf":
	default:
		missing()
		return
	}
	inputs, err := s.repo.(archiveInputs).Inputs(ctx, id)
	if err != nil {
		writeError(w, 500, errcode.InternalError, "failed to load input")
		return
	}
	if len(inputs) == 0 || inputs[0].Ordinal != 0 || inputs[0].ObjectKey == "" {
		missing()
		return
	}
	in := inputs[0]
	if in.SizeBytes <= 0 {
		missing()
		return
	}
	if in.SizeBytes > maxViewSourceBytes {
		writeError(w, 413, errcode.PayloadTooLarge, "source exceeds 64 MiB")
		return
	}
	select {
	case sourceViewSlots <- struct{}{}:
		defer func() { <-sourceViewSlots }()
	default:
		w.Header().Set("Retry-After", "5")
		writeError(w, 429, errcode.RateLimited, "source streaming busy")
		return
	}
	store := s.storage.(repeatStorage)
	reader, err := store.Download(ctx, in.ObjectKey)
	if err != nil {
		if exists, probeErr := store.ObjectExists(ctx, in.ObjectKey); probeErr == nil && !exists {
			missing()
		} else {
			writeError(w, 503, errcode.InternalError, "source storage unavailable")
		}
		return
	}
	defer reader.Close()
	if !s.sessionActive(r) {
		workspaceError(w, accounts.ErrDenied)
		return
	}
	controller := http.NewResponseController(w)
	deadline, _ := ctx.Deadline()
	_ = controller.SetWriteDeadline(deadline)
	defer controller.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="source.bin"`)
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Content-Length", strconv.FormatInt(in.SizeBytes, 10))
	if _, err := io.CopyN(w, reader, in.SizeBytes); err != nil {
		panic(http.ErrAbortHandler)
	}
}
