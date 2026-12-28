package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/settings"
)

type previewSettingsStore interface {
	ReadPreviews(context.Context) (settings.PreviewPolicy, error)
	SavePreviews(context.Context, settings.PreviewPolicy) (settings.PreviewPolicy, error)
	ClearPreviews(context.Context, int64) (settings.PreviewPolicy, error)
}

func (s *Server) previewPolicy(ctx context.Context) (settings.PreviewPolicy, error) {
	store, ok := s.settings.(previewSettingsStore)
	if !ok {
		return settings.DefaultPreviews(), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return store.ReadPreviews(ctx)
}

func previewRevision(raw string) (int64, bool) {
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil && n > 0 && strconv.FormatInt(n, 10) == raw
}

func (s *Server) previewSettingsResponse(w http.ResponseWriter, p settings.PreviewPolicy) {
	policy, stats := s.previews.snapshot(p, time.Now())
	writeJSON(w, http.StatusOK, map[string]any{"policy": policy, "cache": stats})
}

func (s *Server) handlePreviewSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if _, ok := s.settings.(previewSettingsStore); !ok {
		writeError(w, http.StatusNotFound, errcode.NotFound, "preview settings unavailable")
		return
	}
	p, err := s.previewPolicy(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "preview settings unavailable")
		return
	}
	s.previewSettingsResponse(w, p)
}

func (s *Server) handleChangePreviews(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	store, ok := s.settings.(previewSettingsStore)
	if !ok {
		writeError(w, http.StatusNotFound, errcode.NotFound, "preview settings unavailable")
		return
	}
	var p settings.PreviewPolicy
	var revision string
	var enabled *bool
	var memory *int
	fields := map[string]any{"revision": &revision}
	if r.Method == http.MethodPut {
		fields["enabled"] = &enabled
		fields["width"] = &p.Width
		fields["format"] = &p.Format
		fields["cad_mode"] = &p.CADMode
		fields["cache_minutes"] = &p.CacheMinutes
		fields["cache_mib"] = &memory
		fields["cache_entries"] = &p.CacheEntries
	}
	if !clientField(w, r, fields) {
		return
	}
	p.Revision, ok = previewRevision(revision)
	if !ok || r.Method == http.MethodPut && (enabled == nil || memory == nil) {
		writeError(w, http.StatusBadRequest, errcode.InvalidRequest, "invalid preview settings")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var err error
	switch r.Method {
	case http.MethodPut:
		p.Enabled, p.CacheMiB = *enabled, *memory
		p, err = store.SavePreviews(ctx, p)
	case http.MethodPost:
		p, err = store.ClearPreviews(ctx, p.Revision)
	}
	switch {
	case errors.Is(err, settings.ErrStale):
		writeError(w, http.StatusConflict, errcode.InvalidRequest, "preview settings changed")
	case errors.Is(err, settings.ErrLimit):
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid preview settings")
	case err != nil:
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "preview settings unavailable")
	default:
		s.previewSettingsResponse(w, p)
	}
}
