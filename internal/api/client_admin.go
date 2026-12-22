package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/errcode"
)

type ClientAdmin interface {
	ClientLimits(context.Context, uuid.UUID) (clients.QuotaSettings, error)
	SaveClientLimits(context.Context, uuid.UUID, clients.QuotaSettings) error
	Accounts(context.Context) ([]clients.Account, error)
	CreateManaged(context.Context, string, string) (uuid.UUID, error)
	IssueKey(context.Context, uuid.UUID, string, string) (uuid.UUID, error)
	RevokeAccessKey(context.Context, uuid.UUID, string) error
	SetEnabled(context.Context, uuid.UUID, bool) error
}

func (s *Server) SetClientAdmin(repo ClientAdmin, salt []byte) {
	s.clientAdmin = nil
	s.clientKeySalt = nil
	if repo != nil && len(salt) > 0 {
		s.clientAdmin = repo
		s.clientKeySalt = append([]byte(nil), salt...)
	}
}

func (s *Server) requireClientAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if s.clientAdmin == nil {
			writeError(w, http.StatusNotFound, errcode.NotFound, "client management unavailable")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Operator credentials are managed out of band. An operator must not be
// able to issue a key for another operator or lock out the installation.
func (s *Server) managedClient(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "client_id"))
	if err != nil || id == uuid.Nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "client not found")
		return uuid.Nil, false
	}
	if _, operator := s.operators[id]; operator {
		writeError(w, http.StatusConflict, errcode.InvalidRequest, "operator accounts are read-only")
		return uuid.Nil, false
	}
	return id, true
}

func clientMutationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, clients.ErrNotFound):
		writeError(w, http.StatusNotFound, errcode.NotFound, "client or key not found")
	case errors.Is(err, clients.ErrLimitsChanged):
		writeError(w, http.StatusConflict, errcode.InvalidRequest, "limits changed, reload before saving")
	case errors.Is(err, clients.ErrOperator):
		writeError(w, http.StatusConflict, errcode.InvalidRequest, "operator accounts are read-only")
	case errors.Is(err, clients.ErrDisabled):
		writeError(w, http.StatusConflict, errcode.InvalidRequest, "client disabled")
	case errors.Is(err, clients.ErrKeyName):
		writeError(w, http.StatusConflict, errcode.AlreadyExists, "key name already in use")
	default:
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "client update failed")
	}
}

func (s *Server) handleRevokeClientKey(w http.ResponseWriter, r *http.Request) {
	id, ok := s.managedClient(w, r)
	if !ok {
		return
	}
	if err := s.clientAdmin.RevokeAccessKey(r.Context(), id, chi.URLParam(r, "key_id")); err != nil {
		clientMutationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
