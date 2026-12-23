package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/storage"
)

type storageAdmin interface {
	Policy(context.Context) (storage.Policy, error)
	Usage(context.Context) (storage.Usage, error)
	Update(context.Context, uuid.UUID, int, int, bool, bool) (storage.Policy, error)
}

func (s *Server) SetStorageAdmin(admin storageAdmin) { s.storageAdmin = admin }

func (s *Server) storageReady(w http.ResponseWriter) bool {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.storageAdmin == nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "storage administration unavailable")
		return false
	}
	return true
}

func (s *Server) handleStoragePolicy(w http.ResponseWriter, r *http.Request) {
	if !s.storageReady(w) {
		return
	}
	p, err := s.storageAdmin.Policy(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, errcode.InternalError, "storage settings unavailable")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleStorageUsage(w http.ResponseWriter, r *http.Request) {
	if !s.storageReady(w) {
		return
	}
	u, err := s.storageAdmin.Usage(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, errcode.InternalError, "storage usage unavailable")
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) handleSaveRetention(w http.ResponseWriter, r *http.Request) {
	if !s.storageReady(w) {
		return
	}
	var revision uuid.UUID
	var uploads, results *int
	var custom, confirmed *bool
	if !clientField(w, r, map[string]any{"revision": &revision, "uploads_days": &uploads, "results_days": &results, "custom": &custom, "confirm_shorter": &confirmed}) {
		return
	}
	if uploads == nil || results == nil || custom == nil || confirmed == nil {
		writeError(w, http.StatusBadRequest, errcode.InvalidRequest, "null setting")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	p, err := s.storageAdmin.Update(ctx, revision, *uploads, *results, *custom, *confirmed)
	switch {
	case errors.Is(err, storage.ErrConflict):
		writeError(w, http.StatusConflict, errcode.InvalidRequest, "storage settings changed")
	case errors.Is(err, storage.ErrInUse):
		writeError(w, http.StatusConflict, errcode.InvalidRequest, "old inputs still in use")
	case errors.Is(err, storage.ErrInvalid):
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid days or missing confirmation")
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, errcode.InternalError, "storage settings unavailable")
	case !p.Applied:
		writeJSON(w, http.StatusAccepted, p)
	default:
		writeJSON(w, http.StatusOK, p)
	}
}
