package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func (s *Server) handleSystemWorkers(w http.ResponseWriter, r *http.Request) {
	if s.workers == nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to list workers")
		return
	}
	q := r.URL.Query()
	var workers []workerproto.WorkerView
	var err error
	if q.Has("window") {
		if q.Get("include") != "dispatch" || len(q["window"]) != 1 {
			writeError(w, http.StatusBadRequest, errcode.InvalidRequest, "use include=dispatch with one activity window")
			return
		}
		workers, err = s.workers.ListWorkerActivity(r.Context(), q.Get("window"))
		if errors.Is(err, workerproto.ErrActivityWindow) {
			writeError(w, http.StatusBadRequest, errcode.InvalidRequest, err.Error())
			return
		}
	} else {
		workers, err = s.workers.ListWorkers(r.Context())
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to list workers")
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	// The original SystemWorker schema rejects additional properties.
	if q.Get("include") != "dispatch" {
		if workers == nil {
			workers = []workerproto.WorkerView{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"workers": workers})
		return
	}
	type entry struct {
		workerproto.WorkerView
		DispatchState string `json:"dispatch"`
	}
	list := make([]entry, len(workers))
	for i, view := range workers {
		list[i] = entry{WorkerView: view, DispatchState: view.Dispatch}
	}
	writeJSON(w, http.StatusOK, map[string]any{"workers": list})
}

func (s *Server) handleSystemWorkerDisable(w http.ResponseWriter, r *http.Request) {
	s.setWorkerPaused(w, r, true)
}

func (s *Server) handleSystemWorkerEnable(w http.ResponseWriter, r *http.Request) {
	s.setWorkerPaused(w, r, false)
}

func (s *Server) setWorkerPaused(w http.ResponseWriter, r *http.Request, paused bool) {
	workerID, err := uuid.Parse(chi.URLParam(r, "worker_id"))
	if err != nil || workerID == uuid.Nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "worker not found")
		return
	}
	if s.workers == nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "worker administration unavailable")
		return
	}
	err = s.workers.SetWorkerPaused(r.Context(), workerID, paused)
	switch {
	case errors.Is(err, workerproto.ErrWorkerUnavailable):
		writeError(w, http.StatusNotFound, errcode.NotFound, "active worker not found")
	case err != nil:
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to change worker dispatch")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handleSystemWorkerDrain(w http.ResponseWriter, r *http.Request) {
	if s.workers == nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to drain worker")
		return
	}
	workerID, err := uuid.Parse(chi.URLParam(r, "worker_id"))
	if err != nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "worker not found")
		return
	}
	view, err := s.workers.DrainWorker(r.Context(), workerID)
	if errors.Is(err, workerproto.ErrWorkerNotFound) {
		writeError(w, http.StatusNotFound, errcode.NotFound, "worker not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to drain worker")
		return
	}
	writeJSON(w, http.StatusOK, view)
}
