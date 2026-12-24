package api

import (
	"net/http"

	"github.com/tileforge/octoconv/internal/diagnostics"
	"github.com/tileforge/octoconv/internal/errcode"
)

// SetDiagnostics configures optional host reporting before Routes is built.
func (s *Server) SetDiagnostics(reporter *diagnostics.Reporter) { s.diagnostics = reporter }

func (s *Server) handleUIDiagnostics(w http.ResponseWriter, r *http.Request) {
	if !s.diagnostics.UIEnabled() {
		writeError(w, http.StatusNotFound, errcode.NotFound, "UI diagnostics unavailable")
		return
	}
	// JSON null must not turn into a valid zero column.
	u := diagnostics.UIError{Column: -1}
	if !clientField(w, r, map[string]any{
		"kind": &u.Kind, "name": &u.Name, "view": &u.View, "bundle": &u.Bundle, "line": &u.Line, "column": &u.Column,
	}) {
		return
	}
	if !s.diagnostics.ReportUI(u) {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid UI diagnostic")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
