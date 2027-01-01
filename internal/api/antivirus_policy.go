package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/errcode"
)

type scanPolicies interface {
	ScanMode(context.Context, uuid.UUID) (string, error)
	SetScanMode(context.Context, uuid.UUID, string, string) error
}

func (s *Server) handleClientAntivirus(w http.ResponseWriter, r *http.Request) {
	id, ok := s.managedClient(w, r)
	if !ok {
		return
	}
	if s.scanPolicies == nil {
		writeError(w, 404, errcode.NotFound, "antivirus settings unavailable")
		return
	}
	if r.Method == http.MethodPut {
		var old, next string
		if !clientField(w, r, map[string]any{"expected_mode": &old, "mode": &next}) {
			return
		}
		if !clients.ValidScanMode(old) || !clients.ValidScanMode(next) {
			writeError(w, 422, errcode.InvalidRequest, "unknown antivirus mode")
			return
		}
		err := s.scanPolicies.SetScanMode(r.Context(), id, old, next)
		if errors.Is(err, clients.ErrScanModeChanged) {
			writeError(w, 409, errcode.InvalidRequest, "antivirus policy changed, reload settings")
			return
		}
		if err != nil {
			clientMutationError(w, err)
			return
		}
		writeJSON(w, 200, map[string]string{"mode": next})
		return
	}
	mode, err := s.scanPolicies.ScanMode(r.Context(), id)
	if err != nil {
		clientMutationError(w, err)
		return
	}
	writeJSON(w, 200, map[string]string{"mode": mode})
}

// Read per request, including sessions, all API keys and automated submissions.
func (s *Server) scanMode(ctx context.Context) (string, error) {
	if s.scanPolicies == nil {
		return clients.ScanDisabled, nil
	}
	client, ok := auth.ClientFromContext(ctx)
	if !ok || client.ID == uuid.Nil {
		return "", errors.New("missing client")
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	mode, err := s.scanPolicies.ScanMode(bounded, client.ID)
	if err != nil {
		return "", err
	}
	if !clients.ValidScanMode(mode) {
		return "", errors.New("unknown antivirus mode")
	}
	return mode, nil
}
