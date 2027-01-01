package api

import (
	"maps"
	"net/http"
	"net/url"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/search"
)

// A stalled search service must not consume ordinary library slots.
var searchRequests = make(chan struct{}, 4)

func (s *Server) searchGate(next http.Handler) http.Handler {
	return s.libraryAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.search == nil {
			searchUnavailable(w)
			return
		}
		next.ServeHTTP(w, r)
	}), searchRequests)
}

func searchUnavailable(w http.ResponseWriter) {
	writeError(w, 503, errcode.InternalError, "library search unavailable")
}

func searchOptions(r *http.Request) (string, int, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["mode"]) > 1 || len(q["limit"]) > 1 {
		return "", 0, false
	}
	mode, limit := "duplicates", 10
	if q.Has("mode") {
		mode = q.Get("mode")
	}
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
	}
	return mode, limit, err == nil && limit >= 1 && limit <= 20 && (mode == "duplicates" || mode == "size" || mode == "shape")
}

func (s *Server) similarFiles(w http.ResponseWriter, r *http.Request) {
	mode, limit, valid := searchOptions(r)
	if !valid {
		writeError(w, 400, errcode.InvalidRequest, "invalid library search options")
		return
	}
	lib, _ := s.fileLibrary(r)
	ctx := r.Context()
	before, err := lib.Snapshot(ctx)
	if err != nil {
		searchUnavailable(w)
		return
	}
	source, ok := before[chi.URLParam(r, "file_id")]
	if !ok {
		sourceMissing(w)
		return
	}
	q := search.Query{Ref: search.Ref{ID: source.ID, Version: source.Version}, Mode: mode, Limit: limit, Files: searchFiles(before, mode != "duplicates")}
	result, err := s.querySearch(ctx, lib.Client, q, source)
	if err != nil {
		searchUnavailable(w)
		return
	}
	// Even a change outside the returned page can invalidate the counts.
	after, err := lib.Snapshot(ctx)
	if err != nil {
		searchUnavailable(w)
		return
	}
	if !s.searchAuthorized(w, r, lib) {
		return
	}
	if _, ok := after[source.ID]; !ok {
		sourceMissing(w)
		return
	}
	if !maps.Equal(before, after) {
		searchUnavailable(w)
		return
	}
	writeJSON(w, 200, hydrateSearch(result, after, len(q.Files)))
}
