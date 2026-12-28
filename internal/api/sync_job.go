package api

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/jobs"
)

// Admission errors go directly to the caller. A successful admission leaves
// the choice of response to the endpoint, after intake has released its slot.
type admittedJob struct {
	id       uuid.UUID
	workflow bool
	response map[string]any
}

func respondAdmission(w http.ResponseWriter, job admittedJob) {
	if job.id == uuid.Nil {
		return
	}
	if job.workflow {
		writeJSON(w, http.StatusCreated, job.response)
		return
	}
	writeJSON(w, http.StatusAccepted, job.response)
}

func resultWait(q url.Values) (time.Duration, bool) {
	if !q.Has("wait") {
		return 5 * time.Second, true
	}
	n, err := strconv.Atoi(q.Get("wait"))
	if len(q["wait"]) != 1 || err != nil || n < 0 || n > 30 || strconv.Itoa(n) != q.Get("wait") {
		return 0, false
	}
	return time.Duration(n) * time.Second, true
}

func (s *Server) handleSyncJob(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	q, err := url.ParseQuery(r.URL.RawQuery)
	wait, ok := resultWait(q)
	q.Del("wait")
	if err != nil || !ok || len(q) != 0 {
		writeError(w, 400, errcode.InvalidRequest, "expected only wait=0..30 seconds")
		return
	}

	var submission admittedJob
	s.admitJob(w, r, &submission)
	if submission.id == uuid.Nil {
		return
	}
	w.Header().Set("Location", "/v1/jobs/"+submission.id.String())
	if wait == 0 {
		jobPending(w, submission.id)
		return
	}
	select {
	case s.syncSlots <- struct{}{}:
		defer func() { <-s.syncSlots }()
	default:
		jobPending(w, submission.id)
		return
	}
	client, _ := auth.ClientFromContext(r.Context())
	job, err := s.waitForJob(r.Context(), submission.id, client.ID, wait)
	if !s.resultSessionActive(r) {
		workspaceError(w, accounts.ErrDenied)
		return
	}
	if !jobReady(w, submission.id, job, err) {
		return
	}
	s.streamPrimary(w, r, job.ID)
}

// Session resolution may need a database connection even after polling
// finished. Keep that check bounded while the caller holds a wait slot.
func (s *Server) resultSessionActive(r *http.Request) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	return s.sessionActive(r.WithContext(ctx))
}

func jobPending(w http.ResponseWriter, id uuid.UUID) {
	w.Header().Set("Retry-After", "1")
	writeJSON(w, 202, map[string]any{"job_id": id})
}

func jobReady(w http.ResponseWriter, id uuid.UUID, job *jobs.Job, err error) bool {
	switch {
	case errors.Is(err, jobs.ErrNotFound):
		writeError(w, 404, errcode.NotFound, "job not found")
	case err != nil:
		writeError(w, 503, errcode.InternalError, "job status unavailable")
	case job == nil:
		jobPending(w, id)
	case job.Status != jobs.StatusDone:
		writeJSON(w, 409, map[string]any{"job_id": id, "status": job.Status})
	default:
		return true
	}
	return false
}

// A nil job with nil error means the wait expired. A canceled HTTP request
// stops the database reads without changing the admitted job's lifecycle.
func (s *Server) waitForJob(ctx context.Context, id, owner uuid.UUID, wait time.Duration) (*jobs.Job, error) {
	bounded, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for delay := 100 * time.Millisecond; bounded.Err() == nil; delay = min(delay*2, time.Second) {
		job, err := s.repo.Get(bounded, id)
		if bounded.Err() != nil {
			break
		}
		if err != nil {
			return nil, err
		}
		if job == nil || job.ID != id || job.ClientID != owner {
			return nil, jobs.ErrNotFound
		}
		switch job.Status {
		case jobs.StatusDone, jobs.StatusCanceled, jobs.StatusFailed:
			return job, nil
		}
		select {
		case <-bounded.Done():
		case <-time.After(delay):
		}
	}
	return nil, ctx.Err()
}

func (s *Server) primaryOutput(ctx context.Context, id uuid.UUID) (jobs.Output, bool) {
	outputs, err := s.repo.Outputs(ctx, id)
	if err == nil {
		for _, out := range outputs {
			if out.Role == jobs.OutputRolePrimary && out.SizeBytes >= 0 && out.ObjectKey != "" {
				return out, true
			}
		}
	}
	return jobs.Output{}, false
}

func (s *Server) streamPrimary(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	out, found := s.primaryOutput(ctx, id)
	store, ok := s.storage.(archiveDownloader)
	if !found || !ok {
		writeError(w, 503, errcode.InternalError, "job result unavailable")
		return
	}
	body, err := store.Download(ctx, out.ObjectKey)
	if err != nil {
		writeError(w, 503, errcode.InternalError, "job result unavailable")
		return
	}
	defer body.Close()
	// Delay attachment headers until the object yields its first block.
	// A lazy storage read can fail even after a successful stat. In that
	// case the caller still receives JSON and the previously set Location.
	first := make([]byte, min(out.SizeBytes, 8<<10))
	if _, err := io.ReadFull(body, first); err != nil {
		writeError(w, 503, errcode.InternalError, "job result unavailable")
		return
	}
	if !s.resultSessionActive(r.WithContext(ctx)) {
		workspaceError(w, accounts.ErrDenied)
		return
	}
	controller := http.NewResponseController(w)
	deadline, _ := ctx.Deadline()
	_ = controller.SetWriteDeadline(deadline)
	defer controller.SetWriteDeadline(time.Time{})
	name := path.Base(strings.ReplaceAll(out.Filename, "\\", "/"))
	if name == "." || name == ".." || name == "/" || strings.ContainsAny(name, "\r\n\x00") {
		name = "result"
	}
	typ, _, err := mime.ParseMediaType(out.ContentType)
	if err != nil || !strings.Contains(typ, "/") {
		typ = "application/octet-stream"
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Content-Length", strconv.FormatInt(out.SizeBytes, 10))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	if n, err := w.Write(first); err != nil || n != len(first) {
		panic(http.ErrAbortHandler)
	}
	if _, err := io.CopyN(w, body, out.SizeBytes-int64(len(first))); err != nil {
		panic(http.ErrAbortHandler)
	}
	// net/http can otherwise write the last buffered block after the
	// handler has cleared the socket deadline and released its slot.
	if err := controller.Flush(); err != nil {
		panic(http.ErrAbortHandler)
	}
}
