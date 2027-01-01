package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/workflow"
)

func (s *Server) automationAccess(w http.ResponseWriter, r *http.Request) (library.Library, bool) {
	lib, ok := s.fileLibrary(r)
	if !ok || lib.ReadOnly || s.automation == nil {
		sourceMissing(w)
		return library.Library{}, false
	}
	return lib, true
}

func (s *Server) listAutomation(w http.ResponseWriter, r *http.Request) {
	lib, ok := s.automationAccess(w, r)
	if !ok {
		return
	}
	data, err := lib.Automation(r.Context())
	if err != nil {
		libraryError(w, err)
		return
	}
	writeJSON(w, 200, data)
}

func (s *Server) createAutomation(w http.ResponseWriter, r *http.Request) {
	if saved := s.writeAutomation(w, r, ""); saved != nil {
		writeJSON(w, http.StatusCreated, saved)
	}
}

func (s *Server) editAutomation(w http.ResponseWriter, r *http.Request) {
	if saved := s.writeAutomation(w, r, chi.URLParam(r, "rule_id")); saved != nil {
		writeJSON(w, http.StatusOK, saved)
	}
}

func (s *Server) writeAutomation(w http.ResponseWriter, r *http.Request, id string) *library.Rule {
	lib, ok := s.automationAccess(w, r)
	if !ok {
		return nil
	}
	rule := library.Rule{ID: id}
	var enabled *bool
	fields := map[string]any{
		"name": &rule.Name, "event": &rule.Event, "folder_id": &rule.FolderID,
		"source": &rule.Source, "operation": &rule.Operation, "target": &rule.Target,
		"workflow": &rule.Workflow, "enabled": &enabled,
	}
	if id != "" {
		fields["version"] = &rule.Version
	}
	if !clientField(w, r, fields) {
		return nil
	}
	rule.Name = strings.TrimSpace(rule.Name)
	rule.Source = convert.NormalizeFormat(rule.Source)
	rule.Target = convert.NormalizeFormat(rule.Target)
	if enabled == nil || (id != "" && uuid.Validate(rule.Version) != nil) || (rule.Operation != "" && rule.Workflow != "") {
		libraryError(w, library.ErrInvalid)
		return nil
	}
	rule.Enabled = *enabled
	// Pausing must still work when a grant was revoked or a worker is down.
	if rule.Enabled || id == "" {
		if _, _, err := s.automationAction(r.Context(), lib.Client, rule); err != nil {
			libraryError(w, err)
			return nil
		}
	}
	saved, err := lib.SaveRule(r.Context(), rule)
	if err != nil {
		libraryError(w, err)
		return nil
	}
	return &saved
}

func (s *Server) deleteAutomation(w http.ResponseWriter, r *http.Request) {
	lib, ok := s.automationAccess(w, r)
	if !ok {
		return
	}
	version := r.URL.Query().Get("version")
	if uuid.Validate(version) != nil {
		libraryError(w, library.ErrInvalid)
		return
	}
	if err := lib.DeleteRule(r.Context(), chi.URLParam(r, "rule_id"), version); err != nil {
		libraryError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Resolve the exact transition or granted chain both at configuration time
// and at dispatch. Admission checks it again after staging the input.
func (s *Server) automationAction(ctx context.Context, client uuid.UUID, rule library.Rule) (string, time.Time, error) {
	var deadline time.Time
	if rule.Workflow == "" {
		switch rule.Operation {
		case convert.OperationConvert, convert.OperationRender, convert.OperationSanitize, convert.OperationStoryboard:
		default:
			return "", deadline, library.ErrInvalid
		}
		engine, _, ok, err := s.resolveJobPair(ctx, rule.Operation, rule.Source, rule.Target)
		if err != nil {
			return "", deadline, err
		}
		if !ok {
			return "", deadline, library.ErrInvalid
		}
		return engine, deadline, nil
	}
	name, version, ok := parseWorkflowRef(rule.Workflow)
	if !ok || rule.Operation != "" || s.workflows == nil {
		return "", deadline, library.ErrInvalid
	}
	grants, err := s.workflows.Granted(ctx, client, s.engineTimeouts, s.imagePDFAdmission)
	if err != nil {
		return "", deadline, err
	}
	for _, g := range grants {
		if g.Name != name || g.Version != version || !g.Available || len(g.Steps) < 2 ||
			g.Steps[0].Source != rule.Source || g.Steps[len(g.Steps)-1].Target != rule.Target {
			continue
		}
		deadline = time.Now().UTC().Add(time.Duration(g.BudgetSeconds)*time.Second + 15*time.Minute)
		engine, err := s.workflows.FirstEngine(ctx, workflow.AdmitInput{ClientID: client, Name: name, Version: version, Deadline: deadline,
			SourceFormat: rule.Source, Budgets: s.engineTimeouts, AllowImagePDF: s.imagePDFAdmission})
		if errors.Is(err, workflow.ErrRejected) {
			return "", deadline, library.ErrInvalid
		}
		return engine, deadline, err
	}
	return "", deadline, library.ErrInvalid
}
