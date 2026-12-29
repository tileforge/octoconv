package api

import (
	"context"
	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/workerproto"
)

// Storyboard is served exclusively by the optional protocol role.
func (s *Server) storyboard(ctx context.Context, from, to string) (workerproto.Match, bool, error) {
	if s.catalog == nil || !workerproto.StoryboardPair(from, to) || !s.previewBudgetFits(convert.EngineAV) {
		return workerproto.Match{}, false, nil
	}
	m, ok, err := s.catalog.Lookup(
		ctx,
		convert.OperationStoryboard,
		from,
		to,
	)
	return m, ok && m.MatchesStoryboard(), err
}

func (s *Server) storyboardFormats(ctx context.Context) engineFormats {
	// Approval requires the complete, deduplicated set of 15 pairs.
	var result engineFormats
	if _, ok, err := s.storyboard(ctx, "mp4", "png"); err != nil || !ok {
		return result
	}
	for _, from := range []string{"avi", "mkv", "mov", "mp4", "webm"} {
		for _, to := range []string{"json", "png", "webp"} {
			result.Pairs = append(result.Pairs, [2]string{from, to})
		}
	}
	return result
}
