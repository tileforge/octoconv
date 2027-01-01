package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/jobs"
)

type previewParams struct {
	previewVariant
	view, mode string
	opts       json.RawMessage
	wait       time.Duration
}

func parsePreview(raw, source string) (previewParams, bool) {
	p := previewParams{previewVariant: previewVariant{width: 640, format: "png"}}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return p, false
	}
	for key, values := range q {
		if len(values) != 1 || values[0] == "" {
			return p, false
		}
		switch key {
		case "wait", "view", "mode":
		case "width":
			width, err := strconv.Atoi(values[0])
			if err != nil || width < 64 || width > 1280 || strconv.Itoa(width) != values[0] {
				return p, false
			}
			p.width = width
		case "format":
			if values[0] != "png" && values[0] != "webp" {
				return p, false
			}
			p.format = values[0]
		default:
			return p, false
		}
	}
	var ok bool
	p.wait, ok = resultWait(q)
	if !ok {
		return p, false
	}
	switch convert.NormalizeFormat(source) {
	case "step", "iges", "stl":
		p.view, p.mode = q.Get("view"), q.Get("mode")
		if p.view == "" {
			p.view = convert.CADViewIso
		}
		if p.mode == "" {
			p.mode = "technical"
		}
		p.opts, err = json.Marshal(convert.CADOpts{View: p.view, RenderMode: p.mode})
		if err != nil {
			return p, false
		}
		if _, err := convert.ParseCADOpts(p.opts); err != nil {
			return p, false
		}
	default:
		if q.Has("view") || q.Has("mode") {
			return p, false
		}
	}
	return p, true
}

var previewSlots = make(chan struct{}, 4)

// Only callers inside previewGate may queue here, so a saturated endpoint
// cannot accumulate unbounded waiters. Preserve the four active slots and
// the existing limits on temporary inputs and concurrent encoders.
func takePreviewSlot(ctx context.Context, slots chan struct{}) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case slots <- struct{}{}:
		return true
	default:
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case slots <- struct{}{}:
		return true
	case <-timer.C:
		return false
	case <-ctx.Done():
		return false
	}
}

func previewBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	writeError(w, 429, errcode.IntakeBusy, "preview busy")
}

// A request has a single owner. It can return early during the handoff
// from waiting for a render to acquiring a slot for encoding its output.
type previewLease struct{ held bool }

func (l *previewLease) take(ctx context.Context) bool {
	l.held = takePreviewSlot(ctx, previewSlots)
	return l.held
}

func (l *previewLease) release() {
	if l.held {
		<-previewSlots
		l.held = false
	}
}

func (s *Server) handleDynamicPreview(w http.ResponseWriter, r *http.Request) {
	var slot previewLease
	if !slot.take(r.Context()) {
		previewBusy(w)
		return
	}
	defer slot.release()
	file := chi.URLParam(r, "file_id")
	source, ok := s.loadLibrarySource(w, r, file)
	if !ok {
		return
	}
	p, ok := parsePreview(r.URL.RawQuery, source.job.SourceFormat)
	if !ok {
		writeError(w, 400, errcode.InvalidRequest, "invalid preview parameters")
		return
	}
	key := previewKey{client: source.job.ClientID, file: file, version: source.version, view: p.view, mode: p.mode}
	data := s.dynamicImage(w, r, key, source, p, &slot)
	if data == nil {
		return
	}
	// The file may have been deleted or replaced while waiting or encoding.
	if !s.sessionActive(r) {
		workspaceError(w, accounts.ErrDenied)
		return
	}
	current, ok := s.loadLibrarySource(w, r, file)
	if !ok {
		return
	}
	if current.version != key.version {
		sourceMissing(w)
		return
	}
	w.Header().Set("Content-Type", "image/"+p.format)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	if n, err := w.Write(data); err != nil || n != len(data) {
		panic(http.ErrAbortHandler)
	}
	// Keep the library deadline and preview slot until buffered bytes leave.
	if err := http.NewResponseController(w).Flush(); err != nil {
		panic(http.ErrAbortHandler)
	}
}

func (s *Server) startPreview(w http.ResponseWriter, r *http.Request, source repeatSource, opts json.RawMessage) uuid.UUID {
	limit, ok := s.jobAdmission(w, r.Context())
	if !ok {
		return uuid.Nil
	}
	engine, _, found, err := s.resolveJobPair(r.Context(), convert.OperationRender, source.job.SourceFormat, "png")
	if err != nil {
		writeError(w, 500, errcode.InternalError, "failed to check render support")
		return uuid.Nil
	}
	if !found {
		writeError(w, 422, errcode.UnsupportedConversion, "preview unavailable for this format")
		return uuid.Nil
	}
	if !takePreviewSlot(r.Context(), repeatSlots) {
		previewBusy(w)
		return uuid.Nil
	}
	defer func() { <-repeatSlots }()
	var job admittedJob
	s.admitStored(w, r, &job, source, engine, limit, convert.OperationRender, "png", opts, nil)
	return job.id
}

// Serialize admission for this file and camera only. Never hold the gate
// while polling the worker or writing the response body.
func (s *Server) cachedOrStart(w http.ResponseWriter, r *http.Request, e *cachedRender, source repeatSource, p previewParams) ([]byte, uuid.UUID, bool) {
	if !e.lock(r.Context()) {
		writeError(w, 503, errcode.InternalError, "preview timed out")
		return nil, uuid.Nil, false
	}
	defer e.unlock()
	if data := s.previews.lookup(e, p.previewVariant, true); data != nil {
		return data, e.id, false
	}
	if e.id != uuid.Nil {
		return nil, e.id, false
	}
	e.id = s.startPreview(w, r, source, p.opts)
	return nil, e.id, true
}

func (s *Server) dynamicImage(w http.ResponseWriter, r *http.Request, key previewKey, source repeatSource, p previewParams, slot *previewLease) []byte {
	ctx := r.Context()
	policy, err := s.previewPolicy(ctx)
	if err != nil {
		writeError(w, 503, errcode.InternalError, "preview settings unavailable")
		return nil
	}
	e := s.previews.acquire(key, time.Now(), policy)
	if e == nil {
		sourceMissing(w)
		return nil
	}
	defer s.previews.release(key, e)
	data, id, created := s.cachedOrStart(w, r, e, source, p)
	if data != nil || id == uuid.Nil {
		return data
	}

	var job *jobs.Job
	if p.wait > 0 {
		// No file streams, temporary files or per-key locks are held here.
		slot.release()
		job, err = s.waitForJob(ctx, id, key.client, p.wait)
	} else if !created {
		job, err = s.terminalJob(ctx, id, key.client)
	}
	if !s.sessionActive(r) {
		workspaceError(w, accounts.ErrDenied)
		return nil
	}
	if job != nil && job.Status == jobs.StatusDone && !slot.held && !slot.take(ctx) {
		// The job already exists. Tell callers to resume this exact preview
		// instead of rejecting an admitted job or starting another render.
		w.Header().Set("Location", "/v1/jobs/"+id.String())
		jobPending(w, id)
		return nil
	}
	if !e.lock(ctx) {
		writeError(w, 503, errcode.InternalError, "preview timed out")
		return nil
	}
	defer e.unlock()
	if e.id != id {
		writeError(w, 503, errcode.InternalError, "preview changed; retry the request")
		return nil
	}
	if job == nil || job.Status != jobs.StatusDone {
		w.Header().Set("Location", "/v1/jobs/"+id.String())
		if errors.Is(err, jobs.ErrNotFound) || job != nil {
			e.id = uuid.Nil
			s.previews.forget(e)
		}
		jobReady(w, id, job, err)
		return nil
	}
	if data := s.previews.lookup(e, p.previewVariant, false); data != nil {
		return data
	}
	data, err = s.previewImage(ctx, source.store, id, p.previewVariant)
	if err != nil {
		if errors.Is(err, errPreviewImage) {
			e.id = uuid.Nil
			s.previews.forget(e)
		}
		writeError(w, 503, errcode.InternalError, "preview unavailable")
		return nil
	}
	s.previews.remember(key, e, p.previewVariant, data, policy.CacheEpoch)
	return data
}
