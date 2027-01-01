package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/settings"
)

type settingsStore interface {
	Read(context.Context) (settings.Policy, error)
	Save(context.Context, settings.Policy, settings.Bounds) (settings.Policy, error)
}

func (s *Server) SetServerSettings(store settingsStore) { s.settings = store }

// Read on demand so replicas apply the same committed policy without a
// restart, background cache or mutations to shared server configuration.
func (s *Server) serverPolicy(ctx context.Context) (settings.Policy, error) {
	if s.settings == nil {
		return settings.Policy{AcceptJobs: true}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return s.settings.Read(ctx)
}

func (s *Server) jobAdmission(w http.ResponseWriter, ctx context.Context) (int64, bool) {
	p, err := s.serverPolicy(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to read job settings")
		return 0, false
	}
	if !p.AcceptJobs {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusServiceUnavailable, errcode.AdmissionPaused, "new job submissions are paused")
		return 0, false
	}
	return s.uploadLimit(p), true
}

func (s *Server) uploadLimit(p settings.Policy) int64 {
	if p.UploadMiB != nil {
		return min(s.maxUploadByte, int64(*p.UploadMiB)<<20)
	}
	return s.maxUploadByte
}

func (s *Server) linkLifetime(p settings.Policy) time.Duration {
	if p.LinkMinutes != nil {
		return min(s.presignTTL, time.Duration(*p.LinkMinutes)*time.Minute)
	}
	return s.presignTTL
}

func (s *Server) pageSize(p settings.Policy) int {
	n := s.jobsListDefaultPageSize
	if p.PageSize != nil {
		n = *p.PageSize
	}
	return max(1, min(n, s.jobsListMaxPageSize))
}

func (s *Server) settingsBounds() settings.Bounds {
	return settings.Bounds{UploadMiB: int(min(int64(2147483647), s.maxUploadByte>>20)),
		LinkMinutes: min(15, int(s.presignTTL/time.Minute)), PageSize: min(100, s.jobsListMaxPageSize)}
}

func (s *Server) settingsView(p settings.Policy) map[string]any {
	engines := []map[string]any{}
	for _, engine := range convert.AllEngines() {
		formatLimits := map[string]string{}
		for name, n := range s.maxFormatBytes[engine] {
			formatLimits[name] = strconv.FormatInt(n, 10)
		}
		var bytes *string
		if n, ok := s.maxEngineBytes[engine]; ok {
			value := strconv.FormatInt(n, 10)
			bytes = &value
		}
		engines = append(engines, map[string]any{"engine": engine, "max_bytes": bytes, "format_bytes": formatLimits,
			"timeout_seconds": int64(s.engineTimeouts[engine] / time.Second)})
	}
	// Deliberate allowlist. No arbitrary environment, URLs or credentials.
	return map[string]any{
		"policy": p, "maximum": s.settingsBounds(),
		"effective": map[string]any{"upload_bytes": strconv.FormatInt(s.uploadLimit(p), 10), "link_seconds": int64(s.linkLifetime(p) / time.Second), "page_size": s.pageSize(p)},
		"host": map[string]any{
			"upload_bytes": strconv.FormatInt(s.maxUploadByte, 10), "link_seconds": int64(s.presignTTL / time.Second),
			"page_size": s.pageSize(settings.Policy{}), "page_size_max": s.jobsListMaxPageSize,
			"ip_rpm": s.ipRateRPM, "client_rpm": s.clientRateRPM, "inspect_rpm": s.inspectRateRPM,
			"inspect_bytes": strconv.FormatInt(s.inspectMaxUploadBytes, 10), "inspect_concurrency": cap(s.inspectSem.sem),
			"quota_enforcement_disabled": s.quotaEnforcementDisabled, "worker_enrollment": s.workerEnrollment != nil,
			"engines": engines},
	}
}

func (s *Server) handleServerSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.settings == nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "settings unavailable")
		return
	}
	p, err := s.serverPolicy(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "settings unavailable")
		return
	}
	writeJSON(w, http.StatusOK, s.settingsView(p))
}

func (s *Server) handleSaveServerSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.settings == nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "settings unavailable")
		return
	}
	var p settings.Policy
	var accept *bool
	if !clientField(w, r, map[string]any{"revision": &p.Revision, "accept_jobs": &accept,
		"upload_mib": &p.UploadMiB, "link_minutes": &p.LinkMinutes, "page_size": &p.PageSize}) {
		return
	}
	if accept == nil || p.Revision == uuid.Nil {
		writeError(w, http.StatusBadRequest, errcode.InvalidRequest, "revision and accept_jobs are required")
		return
	}
	p.AcceptJobs = *accept
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	saved, err := s.settings.Save(ctx, p, s.settingsBounds())
	switch {
	case errors.Is(err, settings.ErrLimit):
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "value outside host limits")
	case errors.Is(err, settings.ErrStale):
		writeError(w, http.StatusConflict, errcode.InvalidRequest, "server settings changed")
	case err != nil:
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to save server settings")
	default:
		writeJSON(w, http.StatusOK, s.settingsView(saved))
	}
}
