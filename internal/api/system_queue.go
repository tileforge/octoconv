package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/jobs"
)

type queueAdmin interface {
	Queue(context.Context, jobs.QueueFilter) (jobs.QueuePage, error)
	EditQueue(context.Context, jobs.QueueEdit) error
}

func queueFilter(raw string) (jobs.QueueFilter, bool) {
	f := jobs.QueueFilter{Limit: 20}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return f, false
	}
	for k, vs := range values {
		if len(vs) != 1 {
			return f, false
		}
		v := vs[0]
		switch k {
		case "engine":
			if !convert.IsKnownEngine(v) {
				return f, false
			}
			f.Engine = v
		case "state":
			if v != "waiting" && v != "paused" && v != "delayed" {
				return f, false
			}
			f.State = v
		case "priority":
			n, err := strconv.Atoi(v)
			if err != nil || n < -1 || n > 1 || strconv.Itoa(n) != v {
				return f, false
			}
			f.Priority = &n
		case "q":
			if len(v) > 128 || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
				return f, false
			}
			f.Search = strings.TrimSpace(v)
		case "limit":
			f.Limit, err = strconv.Atoi(v)
			if err != nil || f.Limit < 1 || f.Limit > jobs.MaxActivePageSize {
				return f, false
			}
		case "cursor":
			f.Cursor = v
		default:
			return f, false
		}
	}
	return f, true
}

func (s *Server) handleQueue(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	admin, ok := s.repo.(queueAdmin)
	if !ok {
		writeError(w, http.StatusNotFound, errcode.NotFound, "queue unavailable")
		return
	}
	f, ok := queueFilter(r.URL.RawQuery)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid queue filters")
		return
	}
	page, err := admin.Queue(r.Context(), f)
	switch {
	case errors.Is(err, jobs.ErrQueueCursor):
		writeError(w, http.StatusBadRequest, errcode.InvalidCursor, "invalid cursor")
	case err != nil:
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to read queue")
	default:
		writeJSON(w, http.StatusOK, page)
	}
}

func (s *Server) handleQueuePriority(w http.ResponseWriter, r *http.Request) {
	s.editQueue(w, r, "priority")
}

func (s *Server) handleQueuePause(w http.ResponseWriter, r *http.Request) {
	s.editQueue(w, r, "pause")
}

func (s *Server) handleQueueResume(w http.ResponseWriter, r *http.Request) {
	s.editQueue(w, r, "resume")
}

func (s *Server) handleQueueCancel(w http.ResponseWriter, r *http.Request) {
	s.editQueue(w, r, "cancel")
}

func (s *Server) editQueue(w http.ResponseWriter, r *http.Request, action string) {
	w.Header().Set("Cache-Control", "private, no-store")
	admin, ok := s.repo.(queueAdmin)
	id, err := uuid.Parse(chi.URLParam(r, "job_id"))
	if !ok || err != nil || id == uuid.Nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "queue entry not found")
		return
	}
	edit := jobs.QueueEdit{ID: id, Action: action}
	fields := map[string]any{"revision": &edit.Revision}
	var priority *int
	if action == "priority" {
		fields["priority"] = &priority
	}
	if !clientField(w, r, fields) {
		return
	}
	if edit.Revision == "" || len(edit.Revision) > 32 {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid revision")
		return
	}
	if action == "priority" {
		if priority == nil || *priority < -1 || *priority > 1 {
			writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid priority")
			return
		}
		edit.Priority = *priority
	}
	err = admin.EditQueue(r.Context(), edit)
	switch {
	case errors.Is(err, jobs.ErrNotFound):
		writeError(w, http.StatusNotFound, errcode.NotFound, "queue entry not found")
	case errors.Is(err, jobs.ErrQueueChanged):
		writeError(w, http.StatusConflict, errcode.InvalidRequest, "queue entry changed")
	case err != nil:
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to change queue")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
