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
	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
	"github.com/tileforge/octoconv/internal/workerproto"
)

const maxViewSourceBytes = 64 << 20
const maxTextSourceBytes = 4 << 20
const maxSheetSourceBytes = 16 << 20

func sheetSource(format string) bool { return format == "xlsx" || format == "csv" }

func textSource(format string) bool {
	switch format {
	case "txt", "json", "srt", "vtt", "md", "rst", "org", "latex":
		return true
	}
	return false
}

var sourceViewSlots = make(chan struct{}, 4)

func (s *Server) sourceViewAllowed(r *http.Request) bool {
	session, _ := sessionOf(r)
	_, inputs := s.repo.(archiveInputs)
	_, objects := s.storage.(repeatStorage)
	return session.Role != accounts.Viewer && inputs && objects
}

type mediaSourceStore interface {
	ObjectExists(context.Context, string) (bool, error)
	PresignMediaRead(context.Context, string, string, time.Duration) (string, error)
}

func (s *Server) mediaSourceAllowed(r *http.Request) bool {
	_, ok := s.storage.(mediaSourceStore)
	return ok && s.sourceViewAllowed(r)
}

func sourceMissing(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, errcode.NotFound, "source not available")
}

// Resolve the primary input through the job and its owner. Never accept a
// filename, storage key or destination URL from the caller.
func (s *Server) viewInput(w http.ResponseWriter, r *http.Request, media bool) (jobs.Input, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !s.sourceViewAllowed(r) || (media && !s.mediaSourceAllowed(r)) {
		sourceMissing(w)
		return jobs.Input{}, false
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, 400, errcode.InvalidRequest, "invalid job id")
		return jobs.Input{}, false
	}
	ctx := r.Context()
	client, _ := auth.ClientFromContext(ctx)
	job, err := s.repo.Get(ctx, id)
	if errors.Is(err, jobs.ErrNotFound) || (err == nil && (job == nil || job.ClientID != client.ID)) {
		sourceMissing(w)
		return jobs.Input{}, false
	}
	if err != nil {
		writeError(w, 500, errcode.InternalError, "failed to load job")
		return jobs.Input{}, false
	}
	repair := job.Operation == workerproto.RepairOperation && job.SourceFormat == "stl" && job.TargetFormat == "stl" && job.Engine == convert.EngineCAD
	isText := textSource(job.SourceFormat)
	isDocument := sheetSource(job.SourceFormat) || job.SourceFormat == "epub"
	switch job.SourceFormat {
	case "jpg", "jpeg", "png", "webp", "gif", "bmp", "avif", "pdf":
		if media {
			sourceMissing(w)
			return jobs.Input{}, false
		}
	case "mp4", "webm", "mov", "avi", "mkv", "mp3", "wav", "m4a", "ogg":
		if !media {
			sourceMissing(w)
			return jobs.Input{}, false
		}
	default:
		if (!isText && !isDocument && !repair) || media {
			sourceMissing(w)
			return jobs.Input{}, false
		}
	}
	inputs, err := s.repo.(archiveInputs).Inputs(ctx, id)
	if err != nil {
		writeError(w, 500, errcode.InternalError, "failed to load input")
		return jobs.Input{}, false
	}
	if len(inputs) == 0 || inputs[0].Ordinal != 0 || inputs[0].ObjectKey == "" {
		sourceMissing(w)
		return jobs.Input{}, false
	}
	in := inputs[0]
	if in.SizeBytes <= 0 || ((media || isText || isDocument || repair) && (in.Format != job.SourceFormat || in.Filename == "" ||
		in.ObjectKey != storage.InputKey(id, 0, in.Filename))) {
		sourceMissing(w)
		return jobs.Input{}, false
	}
	return in, true
}

// A media element cannot attach a workspace Authorization header to its
// range requests. Sign a single, already authorized object on demand.
func (s *Server) handleMediaSource(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	in, ok := s.viewInput(w, r, true)
	if !ok {
		return
	}
	store := s.storage.(mediaSourceStore)
	exists, err := store.ObjectExists(ctx, in.ObjectKey)
	if err != nil {
		writeError(w, 503, errcode.InternalError, "source storage unavailable")
		return
	}
	if !exists {
		sourceMissing(w)
		return
	}
	policy, err := s.serverPolicy(ctx)
	if err != nil {
		writeError(w, 500, errcode.InternalError, "download settings unavailable")
		return
	}
	if !s.sessionActive(r) {
		workspaceError(w, accounts.ErrDenied)
		return
	}
	url, err := store.PresignMediaRead(ctx, in.ObjectKey, convert.MIMEType(in.Format), s.linkLifetime(policy))
	if err != nil || url == "" {
		writeError(w, 503, errcode.InternalError, "media link unavailable")
		return
	}
	writeJSON(w, 200, map[string]any{"url": url, "format": in.Format, "size_bytes": in.SizeBytes})
}

func (s *Server) handleViewSource(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	in, ok := s.viewInput(w, r.WithContext(ctx), false)
	if !ok {
		return
	}
	if sheetSource(in.Format) && in.SizeBytes > maxSheetSourceBytes {
		writeError(w, 413, errcode.PayloadTooLarge, "spreadsheet source exceeds 16 MiB")
		return
	}
	if textSource(in.Format) && in.SizeBytes > maxTextSourceBytes {
		writeError(w, 413, errcode.PayloadTooLarge, "text source exceeds 4 MiB")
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
			sourceMissing(w)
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
