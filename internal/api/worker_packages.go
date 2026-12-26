package api

import (
	"errors"
	"log"
	"net/http"

	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/workerinstall"
)

func (s *Server) SetWorkerInstaller(m *workerinstall.Manager) { s.installer = m }

func (s *Server) handleWorkerPackages(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.installer == nil {
		writeError(w, 404, errcode.NotFound, "worker packages unavailable")
		return
	}
	writeJSON(w, 200, s.installer.Snapshot())
}

func (s *Server) handleInstallWorker(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.installer == nil {
		writeError(w, 404, errcode.NotFound, "worker packages unavailable")
		return
	}
	var profile, action, revision string
	if !clientField(w, r, map[string]any{"profile": &profile, "action": &action, "revision": &revision}) {
		return
	}
	op, err := s.installer.Start(profile, action, revision)
	if errors.Is(err, workerinstall.ErrOffline) {
		writeError(w, 503, errcode.InternalError, "host installer unavailable")
		return
	}
	if err != nil {
		writeError(w, 409, errcode.InvalidRequest, "refresh the worker catalog")
		return
	}
	client, _ := auth.ClientFromContext(r.Context())
	session, _ := sessionOf(r)
	log.Printf("worker installation id=%s client=%s user=%s action=%s profile=%s version=%s", op.ID, client.ID, session.ID, op.Action, op.Profile, op.Target)
	writeJSON(w, 202, op)
}
