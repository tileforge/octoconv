package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/enrollment"
	"github.com/tileforge/octoconv/internal/errcode"
)

type workerEnrollmentAdmin interface {
	Inventory(context.Context, uuid.UUID) (*enrollment.Inventory, error)
	Issue(context.Context, uuid.UUID, int) (*enrollment.Invitation, error)
	Cancel(context.Context, uuid.UUID, string) error
	Revoke(context.Context, uuid.UUID, string) error
}

func (s *Server) SetWorkerEnrollment(admin workerEnrollmentAdmin) { s.workerEnrollment = admin }

func (s *Server) enrollmentTarget(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	id, err := uuid.Parse(chi.URLParam(r, "worker_id"))
	if err != nil || id == uuid.Nil || s.workerEnrollment == nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "worker enrollment unavailable")
		return uuid.Nil, false
	}
	return id, true
}

func enrollmentError(w http.ResponseWriter, err error) {
	if errors.Is(err, enrollment.ErrDenied) {
		writeError(w, http.StatusNotFound, errcode.NotFound, "worker or credential unavailable")
		return
	}
	writeError(w, http.StatusServiceUnavailable, errcode.InternalError, "worker enrollment unavailable")
}

func (s *Server) handleWorkerEnrollment(w http.ResponseWriter, r *http.Request) {
	id, ok := s.enrollmentTarget(w, r)
	if !ok {
		return
	}
	view, err := s.workerEnrollment.Inventory(r.Context(), id)
	if err != nil {
		enrollmentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleIssueInvitation(w http.ResponseWriter, r *http.Request) {
	id, ok := s.enrollmentTarget(w, r)
	if !ok {
		return
	}
	var seconds int
	if !clientField(w, r, map[string]any{"ttl_seconds": &seconds}) {
		return
	}
	if seconds < 1 || seconds > 3600 {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "ttl_seconds must be between 1 and 3600")
		return
	}
	ticket, err := s.workerEnrollment.Issue(r.Context(), id, seconds)
	if err != nil {
		enrollmentError(w, err)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="join-token.json"`)
	writeJSON(w, http.StatusCreated, ticket)
}

func (s *Server) handleCancelInvitation(w http.ResponseWriter, r *http.Request) {
	id, ok := s.enrollmentTarget(w, r)
	if !ok {
		return
	}
	if err := s.workerEnrollment.Cancel(r.Context(), id, chi.URLParam(r, "ref")); err != nil {
		enrollmentError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRevokeCertificate(w http.ResponseWriter, r *http.Request) {
	id, ok := s.enrollmentTarget(w, r)
	if !ok {
		return
	}
	if err := s.workerEnrollment.Revoke(r.Context(), id, chi.URLParam(r, "serial")); err != nil {
		enrollmentError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
