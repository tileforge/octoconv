package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/presets"
)

// ParseOperatorClientIDs parses the OPERATOR_CLIENT_IDS env value (D-01): a
// comma-separated list of client UUIDs authorized to manage system-scope
// presets over /v1/system/presets. An empty or all-whitespace raw value is
// NOT an error -- it returns an empty, non-nil set, meaning zero operators
// (fail-closed: T-26-03, D-01). Entries are trimmed of surrounding
// whitespace and empty entries between/around commas (e.g. a trailing
// comma) are silently skipped. Any entry that is not a valid UUID makes the
// WHOLE parse fail-loud: the caller (cmd/api/main.go) must log.Fatalf and
// abort startup rather than silently admitting a smaller-than-intended
// operator set (T-26-03).
func ParseOperatorClientIDs(raw string) (map[uuid.UUID]struct{}, error) {
	set := make(map[uuid.UUID]struct{})
	if strings.TrimSpace(raw) == "" {
		return set, nil
	}
	for _, tok := range strings.Split(raw, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		id, err := uuid.Parse(tok)
		if err != nil {
			return nil, fmt.Errorf("invalid OPERATOR_CLIENT_IDS entry %q: %w", tok, err)
		}
		set[id] = struct{}{}
	}
	return set, nil
}

func (s *Server) isOperator(r *http.Request) bool {
	client, ok := auth.ClientFromContext(r.Context())
	if !ok {
		return false
	}
	if v, personal := sessionOf(r); personal && v.Role != accounts.Admin {
		return false
	}
	_, allowed := s.operators[client.ID]
	return allowed
}

// requireOperator gates the /v1/system subtree to callers whose
// resolved client.ID is in s.operators and whose personal role, if any,
// is administrator. It runs
// AFTER auth.Middleware in the chi middleware chain (routes.go), so the
// caller is already authenticated -- this is a second, narrower
// authorization check inside that boundary, not a new identity source
// (T-26-04). A non-operator -- including every caller when s.operators is
// empty (fail-closed) -- receives the exact SAME no-leak 404 body as a
// foreign/nonexistent preset lookup (T-26-02): never 403, and never a
// response distinguishable from an ordinary missing-preset 404.
func (s *Server) requireOperator(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.isOperator(r) {
			writeError(w, http.StatusNotFound, errcode.UnknownPreset, noSuchPreset)
			return
		}
		serveOperator(next, w, r)
	})
}

// The five handlers below mirror presets_handlers.go's user-scope handlers
// exactly in error-mapping discipline, but hardcode presets.ScopeSystem and
// a nil clientID -- they manage system rows DIRECTLY via Get/List/Create/
// Update/Deactivate, never the merged-view GetForClient/ListForClient (D-02/
// D-03). They reuse presetRequest/newPresetResponse/decodePresetRequest/
// validPresetName/noSuchPreset/invalidPresetName from presets_handlers.go
// without redeclaring them. Every route these serve sits behind
// requireOperator (routes.go), so reaching this code already proves the
// caller is an authorized operator.

// handleCreateSystemPreset creates a system-scope preset (D-02/D-04):
// duplicate active name -> 409, invalid opts -> 422, invalid name -> 400.
func (s *Server) handleCreateSystemPreset(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	req, ok := decodePresetRequest(w, r)
	if !ok {
		return
	}
	if !s.validatePresetFeatures(w, r, req) {
		return
	}
	if !validPresetName(req.Name) {
		writeError(w, http.StatusBadRequest, errcode.InvalidRequest, invalidPresetName)
		return
	}
	if err := presets.ValidateOptsJSON(req.Options); err != nil {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidOptions, "invalid opts")
		return
	}

	if _, _, err := s.presetAdmin.Create(ctx, presets.CreateParams{
		Name:         req.Name,
		Scope:        presets.ScopeSystem,
		ClientID:     nil,
		TargetFormat: req.TargetFormat,
		Options:      req.Options,
		Description:  req.Description,
		Operation:    presetOperation(req),
	}); err != nil {
		if errors.Is(err, presets.ErrAlreadyExists) {
			writeError(w, http.StatusConflict, errcode.AlreadyExists, "preset already exists")
			return
		}
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to create preset")
		return
	}

	created, err := s.presetAdmin.Get(ctx, presets.ScopeSystem, nil, req.Name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to load created preset")
		return
	}
	writeJSON(w, http.StatusCreated, newPresetResponse(created))
}

// handleListSystemPresets returns every system-scope preset (D-02); active
// only by default, ?all=true includes inactive versions.
func (s *Server) handleListSystemPresets(w http.ResponseWriter, r *http.Request) {
	s.advertisePresetFeatures(w)
	ctx := r.Context()

	includeInactive := r.URL.Query().Get("all") == "true"
	list, err := s.presetAdmin.List(ctx, presets.ScopeSystem, nil, includeInactive)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to list presets")
		return
	}

	resp := make([]presetResponse, 0, len(list))
	for i := range list {
		resp = append(resp, newPresetResponse(&list[i]))
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleShowSystemPreset returns the active system-scope preset named
// {name}; ErrNotFound -> the uniform no-leak 404 (D-02/D-03).
func (s *Server) handleShowSystemPreset(w http.ResponseWriter, r *http.Request) {
	s.advertisePresetFeatures(w)
	ctx := r.Context()

	name := presetPathName(r)
	if !validPresetName(name) {
		writeError(w, http.StatusBadRequest, errcode.InvalidRequest, invalidPresetName)
		return
	}

	p, err := s.presetAdmin.Get(ctx, presets.ScopeSystem, nil, name)
	if errors.Is(err, presets.ErrNotFound) {
		writeError(w, http.StatusNotFound, errcode.UnknownPreset, noSuchPreset)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to load preset")
		return
	}
	writeJSON(w, http.StatusOK, newPresetResponse(p))
}

// handleUpdateSystemPreset bumps the version of the system-scope preset
// named {name} (D-02/D-03, bump-on-update); ErrNotFound -> the uniform
// no-leak 404.
func (s *Server) handleUpdateSystemPreset(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	name := presetPathName(r)
	if !validPresetName(name) {
		writeError(w, http.StatusBadRequest, errcode.InvalidRequest, invalidPresetName)
		return
	}

	req, ok := decodePresetRequest(w, r)
	if !ok {
		return
	}
	if !s.validatePresetFeatures(w, r, req) {
		return
	}
	if err := presets.ValidateOptsJSON(req.Options); err != nil {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidOptions, "invalid opts")
		return
	}

	if _, err := s.updatePreset(ctx, presets.ScopeSystem, nil, name, req); err != nil {
		if presetMutationFailure(w, err) {
			return
		}
		if errors.Is(err, presets.ErrNotFound) {
			writeError(w, http.StatusNotFound, errcode.UnknownPreset, noSuchPreset)
			return
		}
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to update preset")
		return
	}

	updated, err := s.presetAdmin.Get(ctx, presets.ScopeSystem, nil, name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to load updated preset")
		return
	}
	writeJSON(w, http.StatusOK, newPresetResponse(updated))
}

// handleDeactivateSystemPreset soft-deactivates the system-scope preset
// named {name} -- no hard delete (D-02/D-03); ErrNotFound -> the uniform
// no-leak 404.
func (s *Server) handleDeactivateSystemPreset(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	name := presetPathName(r)
	if !validPresetName(name) {
		writeError(w, http.StatusBadRequest, errcode.InvalidRequest, invalidPresetName)
		return
	}

	expected, ok := expectedPresetVersion(w, r)
	if !ok {
		return
	}
	if err := s.deactivatePreset(ctx, presets.ScopeSystem, nil, name, expected); err != nil {
		if presetMutationFailure(w, err) {
			return
		}
		if errors.Is(err, presets.ErrNotFound) {
			writeError(w, http.StatusNotFound, errcode.UnknownPreset, noSuchPreset)
			return
		}
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to deactivate preset")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"name": name, "is_active": false})
}
