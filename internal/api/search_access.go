package api

import (
	"errors"
	"net/http"

	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/library"
)

func (s *Server) searchAuthorized(w http.ResponseWriter, r *http.Request, lib library.Library) bool {
	ctx := r.Context()
	if session, ok := sessionOf(r); ok && s.accounts != nil {
		current, err := s.accounts.Resolve(ctx, session.SessionID, cookieValue(r))
		if err != nil && !errors.Is(err, accounts.ErrDenied) {
			searchUnavailable(w)
			return false
		}
		if err == nil && current.ID == session.ID && current.ClientID == lib.Client && current.Revision == session.Revision && current.Role == session.Role {
			return true
		}
	} else if key, ok := auth.ParseAPIKey(r.Header.Get("Authorization")); ok {
		client, err := s.resolver.ResolveClient(ctx, key)
		if err != nil && !errors.Is(err, auth.ErrInvalidKey) {
			searchUnavailable(w)
			return false
		}
		if err == nil && client != nil && client.ID == lib.Client {
			return true
		}
	}
	workspaceError(w, accounts.ErrDenied)
	return false
}

func (s *Server) reindexLibrary(w http.ResponseWriter, r *http.Request) {
	lib, _ := s.fileLibrary(r)
	if lib.ReadOnly {
		sourceMissing(w)
		return
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
		writeError(w, 400, errcode.InvalidRequest, "reindex does not accept a body")
		return
	}
	if !s.searchAuthorized(w, r, lib) {
		return
	}
	if err := s.search.index.Reset(r.Context(), lib.Client); err != nil {
		searchUnavailable(w)
		return
	}
	s.notifySearch(lib.Client)
	writeJSON(w, 202, map[string]string{"status": "indexing"})
}
