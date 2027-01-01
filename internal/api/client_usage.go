package api

import (
	"context"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/jobs"
)

type clientUsageReader interface {
	ClientUsageReport(context.Context, uuid.UUID, int) (*jobs.ClientUsage, error)
}

func (s *Server) handleClientUsage(w http.ResponseWriter, r *http.Request) {
	reader, ok := s.usageRepo.(clientUsageReader)
	id, err := uuid.Parse(chi.URLParam(r, "client_id"))
	if !ok || err != nil || id == uuid.Nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "client not found")
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	period := query.Get("period")
	if period == "" {
		period = periodToday
	}
	days := map[string]int{periodToday: 1, "7d": 7, "30d": 30}[period]
	if err != nil || days == 0 || len(query["period"]) > 1 {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid period filter")
		return
	}
	report, err := reader.ClientUsageReport(r.Context(), id, days)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to load client usage")
		return
	}
	if report == nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "client not found")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Period string `json:"period"`
		*jobs.ClientUsage
	}{period, report})
}
