package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/errcode"
)

const browserCookie = "__Host-OctoConv"

type workspaceKey struct{}

func sessionOf(r *http.Request) (accounts.Session, bool) {
	v, ok := r.Context().Value(workspaceKey{}).(accounts.Session)
	return v, ok
}

// SetWorkspace enables local logins on exactly one trusted browser origin.
// The upstream Host header is rewritten by the bundled reverse proxy.
func (s *Server) SetWorkspace(store *accounts.Store, origin string) error {
	if origin == "" {
		s.accounts = nil
		s.workspaceOrigin = ""
		return nil
	}
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil || origin != u.Scheme+"://"+u.Host ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))) {
		return errors.New("WORKSPACE_ORIGIN must be an HTTPS origin or HTTP loopback origin without a trailing slash")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return errors.New("invalid WORKSPACE_ORIGIN port")
		}
	}
	s.accounts = store
	s.workspaceOrigin = origin
	return nil
}

func (s *Server) workspaceRequest(r *http.Request) bool {
	if s.accounts == nil {
		return false
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return r.Method == http.MethodGet
	}
	return len(origins) == 1 && origins[0] == s.workspaceOrigin
}

func cookieValue(r *http.Request) string {
	cookies := r.CookiesNamed(browserCookie)
	if len(cookies) != 1 {
		return ""
	}
	return cookies[0].Value
}

func writeSessionCookie(w http.ResponseWriter, value string, until time.Time) {
	cookie := http.Cookie{Name: browserCookie, Value: value, Secure: true, HttpOnly: true, Path: "/", SameSite: http.SameSiteStrictMode, Expires: until}
	if value == "" {
		cookie.MaxAge = -1
	}
	http.SetCookie(w, &cookie)
}

func (s *Server) authenticate(next http.Handler) http.Handler {
	keys := auth.Middleware(s.resolver)(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Fields(r.Header.Get("Authorization"))
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Session") {
			keys.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		id, err := uuid.Parse(parts[1])
		if err != nil || !s.workspaceRequest(r) || len(r.Header.Values("Authorization")) != 1 {
			workspaceError(w, accounts.ErrDenied)
			return
		}
		session, err := s.accounts.Resolve(r.Context(), id, cookieValue(r))
		if err != nil {
			workspaceError(w, err)
			return
		}
		// Viewer exceptions are explicit read operations and session maintenance.
		if session.Role == accounts.Viewer && r.Method != http.MethodGet &&
			!(r.Method == http.MethodPost && (r.URL.Path == "/v1/jobs/archive" || r.URL.Path == "/v1/auth/logout" ||
				r.URL.Path == "/v1/auth/password" || r.URL.Path == "/v1/diagnostics/ui")) {
			workspaceError(w, accounts.ErrMissing)
			return
		}
		ctx := auth.WithClient(r.Context(), &clients.Client{ID: session.ClientID, Name: session.ClientName})
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, workspaceKey{}, session)))
	})
}

func (s *Server) sessionActive(r *http.Request) bool {
	if v, ok := sessionOf(r); ok {
		current, err := s.accounts.Resolve(r.Context(), v.SessionID, cookieValue(r))
		return err == nil && current.Revision == v.Revision
	}
	return true
}

// Personal accounts never inherit operator rights from an API client alone.
func (s *Server) canOperate(r *http.Request) bool {
	if s.isOperator(r) {
		return true
	}
	v, ok := sessionOf(r)
	_, allowed := s.operators[v.ClientID]
	return ok && allowed && v.Role == accounts.Operator
}

func (s *Server) requireOperations(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.canOperate(r) {
			writeError(w, http.StatusNotFound, errcode.UnknownPreset, noSuchPreset)
			return
		}
		serveOperator(next, w, r)
	})
}

func serveOperator(next http.Handler, w http.ResponseWriter, r *http.Request) {
	c, _ := auth.ClientFromContext(r.Context())
	name := c.Name
	if v, ok := sessionOf(r); ok {
		name = v.Login
	}
	next.ServeHTTP(w, r.WithContext(audit.Operator(r.Context(), c.ID, name)))
}

func workspaceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, accounts.ErrDenied):
		writeError(w, 401, errcode.Unauthorized, "invalid credentials or expired session")
	case errors.Is(err, accounts.ErrMissing):
		writeError(w, 404, errcode.NotFound, "unavailable")
	case errors.Is(err, accounts.ErrConflict):
		writeError(w, 409, errcode.InvalidRequest, "login unavailable or account changed")
	case errors.Is(err, accounts.ErrInvalid):
		writeError(w, 422, errcode.InvalidRequest, "invalid login, password or role")
	case errors.Is(err, accounts.ErrBusy):
		w.Header().Set("Retry-After", "2")
		writeError(w, 429, errcode.RateLimited, "password service busy")
	default:
		writeError(w, 500, errcode.InternalError, "account service unavailable")
	}
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.accounts == nil {
		workspaceError(w, accounts.ErrMissing)
		return
	}
	if !s.workspaceRequest(r) || r.Header.Get("X-Octoconv-Workspace") != "v1" {
		workspaceError(w, accounts.ErrDenied)
		return
	}
	var login, password string
	if !clientField(w, r, map[string]any{"login": &login, "password": &password}) {
		return
	}
	session, token, err := s.accounts.Login(r.Context(), login, password, cookieValue(r))
	if err != nil {
		workspaceError(w, err)
		return
	}
	writeSessionCookie(w, token, session.Expires)
	writeJSON(w, 200, session)
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	v, ok := sessionOf(r)
	if !ok {
		workspaceError(w, accounts.ErrDenied)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	v, ok := sessionOf(r)
	if !ok {
		workspaceError(w, accounts.ErrDenied)
		return
	}
	if err := s.accounts.Logout(r.Context(), v.SessionID); err != nil {
		workspaceError(w, err)
		return
	}
	writeSessionCookie(w, "", time.Time{})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePassword(w http.ResponseWriter, r *http.Request) {
	v, ok := sessionOf(r)
	if !ok {
		workspaceError(w, accounts.ErrDenied)
		return
	}
	var current, password string
	if !clientField(w, r, map[string]any{"current_password": &current, "password": &password}) {
		return
	}
	if err := s.accounts.ChangePassword(r.Context(), v, current, password); err != nil {
		if errors.Is(err, accounts.ErrDenied) {
			err = accounts.ErrInvalid
		}
		workspaceError(w, err)
		return
	}
	writeSessionCookie(w, "", time.Time{})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) accountActor(w http.ResponseWriter, r *http.Request) (accounts.Actor, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	c, ok := auth.ClientFromContext(r.Context())
	if s.accounts == nil || !ok {
		workspaceError(w, accounts.ErrMissing)
		return accounts.Actor{}, false
	}
	v, _ := sessionOf(r)
	return accounts.Actor{ClientID: c.ID, UserID: v.ID, SessionID: v.SessionID}, true
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.accountActor(w, r)
	if !ok {
		return
	}
	users, err := s.accounts.List(r.Context(), actor)
	if err != nil {
		workspaceError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"users": users, "operator_client_id": actor.ClientID, "self": actor.UserID})
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.accountActor(w, r)
	if !ok {
		return
	}
	var login, role, password string
	var id uuid.UUID
	if !clientField(w, r, map[string]any{"client_id": &id, "login": &login, "role": &role, "password": &password}) {
		return
	}
	if err := s.accounts.Create(r.Context(), actor, id, login, role, password); err != nil {
		workspaceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUserAccess(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.accountActor(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "user_id"))
	if err != nil {
		workspaceError(w, accounts.ErrMissing)
		return
	}
	var role string
	var enabled *bool
	var revision uuid.UUID
	if !clientField(w, r, map[string]any{"revision": &revision, "role": &role, "enabled": &enabled}) {
		return
	}
	if enabled == nil {
		workspaceError(w, accounts.ErrInvalid)
		return
	}
	if err := s.accounts.Access(r.Context(), actor, id, revision, role, *enabled); err != nil {
		workspaceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleResetUserPassword(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.accountActor(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "user_id"))
	if err != nil {
		workspaceError(w, accounts.ErrMissing)
		return
	}
	var password string
	var revision uuid.UUID
	if !clientField(w, r, map[string]any{"revision": &revision, "password": &password}) {
		return
	}
	if err := s.accounts.Reset(r.Context(), actor, id, revision, password); err != nil {
		workspaceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
