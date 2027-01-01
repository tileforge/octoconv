package api

import (
	"net/http"

	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/errcode"
)

func (s *Server) workflowAccess(r *http.Request) string {
	if s.isOperator(r) {
		return "manage"
	}
	if v, ok := sessionOf(r); ok && v.Role == accounts.Viewer {
		return "view"
	}
	return "run"
}

func (s *Server) handleWorkflowCatalog(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.workflows == nil {
		writeError(w, 404, errcode.NotFound, "workflows unavailable")
		return
	}
	options, err := s.workflows.Catalog(r.Context(), s.engineTimeouts, s.imagePDFAdmission)
	if err != nil {
		writeError(w, 500, errcode.InternalError, "could not read workflow catalog")
		return
	}
	client, _ := auth.ClientFromContext(r.Context())
	writeJSON(w, 200, map[string]any{"steps": options, "client_id": client.ID})
}

func (s *Server) handleGrantedWorkflows(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.workflows == nil {
		writeError(w, 404, errcode.NotFound, "workflows unavailable")
		return
	}
	client, _ := auth.ClientFromContext(r.Context())
	defs, err := s.workflows.Granted(r.Context(), client.ID, s.engineTimeouts, s.imagePDFAdmission)
	if err != nil {
		writeError(w, 500, errcode.InternalError, "could not read workflows")
		return
	}
	writeJSON(w, 200, map[string]any{"workflows": defs})
}
