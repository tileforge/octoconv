package api

import (
	"errors"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
	"github.com/tileforge/octoconv/internal/workflow"
)

func (s *Server) admitWorkflow(w http.ResponseWriter, r *http.Request, accepted *admittedJob, operation, correlationID string) {
	if operation != operationConv || r.Form.Get(formFieldPreset) != "" || r.Form.Get(formFieldTarget) != "" {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "workflow cannot be combined with preset or target")
		return
	}
	name, version, ok := parseWorkflowRef(r.Form.Get(formFieldWorkflow))
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid workflow")
		return
	}
	deadline, err := time.Parse(time.RFC3339, r.Form.Get(formFieldDeadline))
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid deadline")
		return
	}
	if s.workflows == nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to create job")
		return
	}
	// handleCreateJob has already parsed the entire form under its intake slot.
	if r.MultipartForm == nil || len(r.MultipartForm.File[formFieldFile]) == 0 {
		writeError(w, http.StatusBadRequest, errcode.MissingFile, "missing file")
		return
	}
	files := r.MultipartForm.File[formFieldFile]
	if len(files) > 1 {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "this conversion accepts a single file")
		return
	}
	header := files[0]
	file, err := header.Open()
	if err != nil {
		writeError(w, http.StatusBadRequest, errcode.MissingFile, "missing file")
		return
	}
	defer file.Close()
	source := convert.NormalizeFormat(strings.TrimPrefix(path.Ext(path.Base(header.Filename)), "."))
	if source == "" {
		writeError(w, http.StatusBadRequest, errcode.InvalidRequest, "cannot determine source format from filename")
		return
	}
	callbackURL := r.Form.Get(formFieldCallbackURL)
	if callbackURL != "" {
		if err := validateCallbackURL(callbackURL); err != nil {
			writeError(w, http.StatusBadRequest, errcode.InvalidRequest, "invalid callback_url")
			return
		}
	}
	if s.storage == nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to store upload")
		return
	}
	client, _ := auth.ClientFromContext(r.Context())
	engine, err := s.workflows.FirstEngine(r.Context(), workflow.AdmitInput{
		AllowImagePDF: s.imagePDFAdmission,
		ClientID:      client.ID,
		Name:          name,
		Version:       version,
		SourceFormat:  source,
		Deadline:      deadline,
		Budgets:       s.engineTimeouts,
	})
	if errors.Is(err, workflow.ErrRejected) {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid workflow")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to create job")
		return
	}
	if limit, perFormat, gated := s.sizeLimit(engine, source); gated && header.Size > limit {
		msg := "file exceeds size limit for this conversion type"
		if perFormat {
			msg = formatLimitMessage(source, limit)
		}
		writeError(w, http.StatusRequestEntityTooLarge, errcode.PayloadTooLarge, msg)
		return
	}
	jobID := uuid.New()
	filename := path.Base(header.Filename)
	key := storage.InputKey(jobID, 0, filename)
	contentType := convert.MIMEType(source)
	if err := s.storage.Upload(r.Context(), key, file, header.Size, contentType); err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to store upload")
		return
	}
	jobID, err = s.workflows.Admit(r.Context(), workflow.AdmitInput{
		AllowImagePDF:   s.imagePDFAdmission,
		ClientID:        client.ID,
		Name:            name,
		Version:         version,
		SourceFormat:    source,
		Deadline:        deadline,
		Budgets:         s.engineTimeouts,
		InputBytes:      header.Size,
		CallbackURL:     callbackURL,
		ProgressWebhook: callbackURL != "" && r.Form.Get(formFieldProgressWebhook) == "true",
		CorrelationID:   correlationID,
		JobID:           jobID,
		File: &workflow.AdmitFile{
			ObjectKey:   key,
			Filename:    filename,
			Format:      source,
			SizeBytes:   header.Size,
			ContentType: contentType,
		},
	})
	if errors.Is(err, workflow.ErrRejected) || errors.Is(err, workflow.ErrConflict) {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid workflow")
		return
	}
	if msg, retryAfter, ok := quotaRejection(err); ok {
		writeQuotaError(w, msg, retryAfter)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to create job")
		return
	}
	accepted.id, accepted.workflow = jobID, true
	accepted.response = map[string]any{
		"job_id": jobID,
		"status": jobs.StatusQueued,
	}
}

func parseWorkflowRef(raw string) (string, int, bool) {
	name, ver, ok := strings.Cut(raw, "@")
	if !ok || name == "" || strings.Contains(ver, "@") {
		return "", 0, false
	}
	n, err := strconv.Atoi(ver)
	if err != nil || n < 1 || strconv.Itoa(n) != ver {
		return "", 0, false
	}
	return name, n, true
}

func (s *Server) handleJobWorkflow(w http.ResponseWriter, r *http.Request) {
	if s.workflows == nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to load job")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, errcode.InvalidRequest, "invalid job id")
		return
	}
	client, _ := auth.ClientFromContext(r.Context())
	view, err := s.workflows.Status(r.Context(), client.ID, id)
	if errors.Is(err, workflow.ErrNotFound) {
		writeError(w, http.StatusNotFound, errcode.NotFound, "job not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to load job")
		return
	}
	// Keep the closed JSON contract intact. Bound the optional escaped
	// reference so even long legacy names fit proxy response headers.
	w.Header().Set("Cache-Control", "private, no-store")
	if ref := url.PathEscape(view.Name) + "@" + strconv.Itoa(view.Version); view.Name != "" && len(ref) <= 512 {
		w.Header().Set("X-Octoconv-Workflow-Ref", ref)
	}
	if view.StoppedStep != uuid.Nil {
		w.Header().Set("X-Octoconv-Workflow-Stopped-Step", view.StoppedStep.String())
	}
	steps := make([]map[string]any, 0, len(view.Steps))
	for _, step := range view.Steps {
		steps = append(steps, map[string]any{
			"step_id":            step.StepID,
			"capability_id":      step.CapabilityID,
			"capability_version": step.CapabilityVersion,
			"source_format":      step.SourceFormat,
			"target_format":      step.TargetFormat,
			"progress_pct":       nil,
		})
	}
	var current any
	if view.CurrentStep != uuid.Nil {
		current = view.CurrentStep
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       view.Status,
		"current_step": current,
		"steps":        steps,
	})
}
