package api

import (
	"context"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/workerproto"
)

// Use the same approval and attempt budget for discovery, estimates and intake.
func (s *Server) docParse(ctx context.Context, target string) (workerproto.Match, bool, error) {
	if s.catalog == nil || !s.previewBudgetFits(convert.EngineDocument) {
		return workerproto.Match{}, false, nil
	}
	match, found, err := s.catalog.Lookup(
		ctx,
		convert.OperationConvert,
		"pdf",
		target,
	)
	return match, found && match.MatchesDocParse(), err
}

func (s *Server) docParseTargets(ctx context.Context) []string {
	var targets []string
	for _, target := range []string{"md", "json"} {
		if _, ok, err := s.docParse(ctx, target); err == nil && ok {
			targets = append(targets, target)
		}
	}
	return targets
}
