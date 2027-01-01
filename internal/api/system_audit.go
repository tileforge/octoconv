package api

import (
	"context"
	"net/http"

	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/errcode"
)

type auditLog interface {
	List(context.Context, audit.Filter) (audit.Page, error)
}

func (s *Server) SetAuditLog(log auditLog) { s.auditLog = log }

func (s *Server) handleAuditLog(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.auditLog == nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "audit unavailable")
		return
	}
	f, ok := auditFilters(r.URL.RawQuery)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid audit filter")
		return
	}
	page, err := s.auditLog.List(r.Context(), f)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to read operator events")
		return
	}
	writeJSON(w, http.StatusOK, page)
}
