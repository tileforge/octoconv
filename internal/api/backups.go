package api

import (
	"errors"
	"log"
	"net/http"

	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/backups"
	"github.com/tileforge/octoconv/internal/errcode"
)

func (s *Server) SetBackups(manager *backups.Manager) { s.backups = manager }

func (s *Server) handleBackups(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.backups == nil {
		writeError(w, 404, errcode.NotFound, "backup manager unavailable")
		return
	}
	writeJSON(w, http.StatusOK, s.backups.Snapshot())
}

func (s *Server) handleBackupAction(w http.ResponseWriter, r *http.Request) {
	if s.backups == nil {
		writeError(w, 404, errcode.NotFound, "backup manager unavailable")
		return
	}
	var c backups.Command
	var confirm *bool
	if !clientField(w, r, map[string]any{"revision": &c.Revision, "action": &c.Action, "archive": &c.Archive, "confirm": &confirm}) {
		return
	}
	if confirm == nil || !*confirm || (c.Action != "create" && c.Action != "verify") {
		writeError(w, 422, errcode.InvalidRequest, "explicit backup confirmation required")
		return
	}
	s.startBackup(w, r, c)
}

func (s *Server) handleBackupPolicy(w http.ResponseWriter, r *http.Request) {
	if s.backups == nil {
		writeError(w, 404, errcode.NotFound, "backup manager unavailable")
		return
	}
	var revision, at string
	var daily, confirm *bool
	var keep, age *int
	if !clientField(w, r, map[string]any{"revision": &revision, "daily": &daily, "at": &at, "keep": &keep, "max_age_hours": &age, "confirm": &confirm}) {
		return
	}
	if daily == nil || keep == nil || age == nil || confirm == nil || !*confirm {
		writeError(w, 422, errcode.InvalidRequest, "invalid or unconfirmed backup settings")
		return
	}
	p := backups.Policy{Daily: *daily, At: at, Keep: *keep, MaxAge: *age}
	if !p.Valid() {
		writeError(w, 422, errcode.InvalidRequest, "invalid backup settings")
		return
	}
	s.startBackup(w, r, backups.Command{Action: "settings", Revision: revision, Policy: &p})
}

func (s *Server) startBackup(w http.ResponseWriter, r *http.Request, c backups.Command) {
	w.Header().Set("Cache-Control", "private, no-store")
	op, err := s.backups.Start(c)
	switch {
	case errors.Is(err, backups.ErrOffline):
		writeError(w, 503, errcode.InternalError, "backup manager offline")
	case errors.Is(err, backups.ErrInvalid):
		writeError(w, 422, errcode.InvalidRequest, "invalid backup request")
	case err != nil:
		writeError(w, 409, errcode.InvalidRequest, "refresh backup state")
	default:
		client, _ := auth.ClientFromContext(r.Context())
		user, _ := sessionOf(r)
		log.Printf("backup request id=%s client=%s user=%s action=%s", op.ID, client.ID, user.ID, op.Action)
		writeJSON(w, http.StatusAccepted, op)
	}
}
