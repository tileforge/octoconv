package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/jobs"
)

type activeJobReader interface {
	ClientActiveJobs(context.Context, uuid.UUID, jobs.ActiveJobFilter) (*jobs.ActiveJobPage, error)
}

func activeJobParams(raw string) (jobs.ActiveJobFilter, string, bool) {
	q, err := url.ParseQuery(raw)
	var f jobs.ActiveJobFilter
	if err != nil {
		return f, "", false
	}
	for name, values := range q {
		if len(values) != 1 {
			return f, "", false
		}
		switch name {
		case "cursor", "limit", "engine", "status":
		default:
			return f, "", false
		}
	}
	f.Status, f.Engine = q.Get("status"), q.Get("engine")
	if f.Status != "" && f.Status != jobs.StatusQueued && f.Status != jobs.StatusActive {
		return f, "", false
	}
	if f.Engine != "" && !convert.IsKnownEngine(f.Engine) {
		return f, "", false
	}
	f.Limit = 20
	if q.Has("limit") {
		f.Limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || f.Limit < 1 || f.Limit > jobs.MaxActivePageSize {
			return f, "", false
		}
	}
	return f, q.Get("cursor"), true
}

func (s *Server) handleClientActiveJobs(w http.ResponseWriter, r *http.Request) {
	reader, ok := s.repo.(activeJobReader)
	id, err := uuid.Parse(chi.URLParam(r, "client_id"))
	if !ok || err != nil || id == uuid.Nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "client not found")
		return
	}
	filter, token, valid := activeJobParams(r.URL.RawQuery)
	if !valid {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid active job filters")
		return
	}
	if token != "" {
		cursor, err := jobs.DecodeCursor(token)
		if err != nil || !cursor.Matches(filter.Scope(id)) {
			writeError(w, http.StatusBadRequest, errcode.InvalidCursor, "invalid cursor")
			return
		}
		filter.After = &cursor
	}
	page, err := reader.ClientActiveJobs(r.Context(), id, filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to load active jobs")
		return
	}
	if page == nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "client not found")
		return
	}
	writeJSON(w, http.StatusOK, page)
}
