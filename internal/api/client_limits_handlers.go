package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/errcode"
)

type clientLimitsView struct {
	ClientID uuid.UUID `json:"client_id"`
	Disabled bool      `json:"quota_enforcement_disabled"`
	limitUpdate
}

func (s *Server) handleClientLimits(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "client_id"))
	if err != nil || id == uuid.Nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "client not found")
		return
	}
	cfg, err := s.clientAdmin.ClientLimits(r.Context(), id)
	if err != nil {
		if errors.Is(err, clients.ErrNotFound) {
			writeError(w, http.StatusNotFound, errcode.NotFound, "client not found")
		} else {
			writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to load client limits")
		}
		return
	}
	byEngine := make(map[string]clients.Limit, len(cfg.Limits))
	for _, l := range cfg.Limits {
		byEngine[l.Engine] = l
	}
	view := clientLimitsView{ClientID: id, Disabled: s.quotaEnforcementDisabled}
	view.Mode, view.Revision = cfg.Mode, cfg.Revision
	for _, engine := range convert.AllEngines() {
		l := byEngine[engine]
		view.Limits = append(view.Limits, engineLimit{Engine: engine, Concurrent: l.MaxConcurrent, DailyJobs: decimalCap(l.MaxDailyJobs), DailyBytes: decimalCap(l.MaxDailyBytes)})
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleSaveClientLimits(w http.ResponseWriter, r *http.Request) {
	id, ok := s.managedClient(w, r)
	if !ok {
		return
	}
	var body limitUpdate
	if !clientField(w, r, map[string]any{"enforcement_mode": &body.Mode, "revision": &body.Revision, "limits": &body.Limits}) {
		return
	}
	settings, ok := body.settings()
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid client limits")
		return
	}
	if err := s.clientAdmin.SaveClientLimits(r.Context(), id, settings); err != nil {
		clientMutationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
