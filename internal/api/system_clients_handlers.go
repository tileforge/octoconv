package api

import (
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/errcode"
)

func (s *Server) handleSystemClients(w http.ResponseWriter, r *http.Request) {
	list, err := s.clientAdmin.Accounts(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to list clients")
		return
	}
	for i := range list {
		if _, configured := s.operators[list[i].ID]; configured {
			list[i].Operator = true
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"clients": list})
}

func (s *Server) handleCreateClient(w http.ResponseWriter, r *http.Request) {
	name, ok := clientName(w, r)
	if !ok {
		return
	}
	s.issueClientSecret(w, r, uuid.Nil, name)
}

func (s *Server) handleIssueClientKey(w http.ResponseWriter, r *http.Request) {
	id, ok := s.managedClient(w, r)
	if !ok {
		return
	}
	name, ok := clientName(w, r)
	if !ok {
		return
	}
	if strings.EqualFold(name, "primary") || strings.EqualFold(name, "secondary") {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "key name reserved for CLI")
		return
	}
	s.issueClientSecret(w, r, id, name)
}

func (s *Server) issueClientSecret(w http.ResponseWriter, r *http.Request, id uuid.UUID, name string) {
	raw, err := auth.GenerateKey()
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "key generation failed")
		return
	}
	digest := auth.HashKey(s.clientKeySalt, raw)
	keyID, keyName := "primary", "primary"
	if id == uuid.Nil {
		id, err = s.clientAdmin.CreateManaged(r.Context(), name, digest)
	} else {
		var key uuid.UUID
		key, err = s.clientAdmin.IssueKey(r.Context(), id, name, digest)
		keyID, keyName = key.String(), name
	}
	if err != nil {
		clientMutationError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"client_id": id, "key_id": keyID, "key_name": keyName, "api_key": raw})
}

func (s *Server) handleClientAccess(w http.ResponseWriter, r *http.Request) {
	id, ok := s.managedClient(w, r)
	if !ok {
		return
	}
	var enabled *bool
	if !clientField(w, r, map[string]any{"enabled": &enabled}) {
		return
	}
	if enabled == nil {
		writeError(w, http.StatusBadRequest, errcode.InvalidRequest, "enabled must be a boolean")
		return
	}
	if err := s.clientAdmin.SetEnabled(r.Context(), id, *enabled); err != nil {
		clientMutationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
