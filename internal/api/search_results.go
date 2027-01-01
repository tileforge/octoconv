package api

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/search"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func searchStep(e library.Entry) bool {
	resolveLibraryFormat(&e)
	return convert.NormalizeFormat(e.Format) == "step"
}

func searchFiles(entries map[string]library.Entry, geometry bool) []search.File {
	files := make([]search.File, 0, len(entries))
	for _, e := range entries {
		step := searchStep(e)
		if !geometry || step {
			files = append(files, search.File{Ref: search.Ref{ID: e.ID, Version: e.Version}, Step: step})
		}
	}
	return files
}

func (s *Server) fingerprintEngine(ctx context.Context) (string, bool) {
	ctx = withFingerprintAdmission(ctx)
	engine, _, ok, err := s.resolveJobPair(ctx, workerproto.FingerprintOperation, "step", "json")
	return engine, ok && err == nil
}

func (s *Server) querySearch(ctx context.Context, owner uuid.UUID, q search.Query, source library.Entry) (search.Results, error) {
	if q.Mode == "duplicates" {
		return s.search.index.Query(ctx, owner, q)
	}
	if !searchStep(source) {
		return search.Results{Status: "unavailable", Indexed: new(int)}, nil
	}
	result, err := s.search.index.Query(ctx, owner, q)
	if err == nil {
		if _, ok := s.fingerprintEngine(ctx); !ok {
			result.Status = "unavailable"
			result.Matches = slices.DeleteFunc(result.Matches, func(m search.Match) bool { return m.Match != "duplicate" })
		}
	}
	return result, err
}

type libraryMatch struct {
	File       library.Entry `json:"file"`
	Match      string        `json:"match"`
	Score      float64       `json:"score"`
	Scale      *float64      `json:"scale,omitempty"`
	HolesDelta *int          `json:"holes_delta,omitempty"`
}

type libraryResults struct {
	Status  string         `json:"status"`
	Indexed int            `json:"indexed"`
	Total   int            `json:"total"`
	Matches []libraryMatch `json:"matches"`
}

func hydrateSearch(res search.Results, entries map[string]library.Entry, total int) libraryResults {
	out := libraryResults{Status: res.Status, Indexed: *res.Indexed, Total: total, Matches: make([]libraryMatch, 0, len(res.Matches))}
	for _, m := range res.Matches {
		file := entries[m.ID]
		resolveLibraryFormat(&file)
		out.Matches = append(out.Matches, libraryMatch{File: file, Match: m.Match, Score: *m.Score, Scale: m.Scale, HolesDelta: m.HolesDelta})
	}
	return out
}
