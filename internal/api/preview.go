package api

import (
	"context"
	"time"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/workerproto"
)

type previewCatalog interface {
	PreviewFormats(context.Context) (map[string][]convert.Pair, error)
}

func (s *Server) previewBudgetFits(engine string) bool {
	// Non-positive timeouts use the same 120 s fallback as job admission.
	return s.engineTimeouts[engine] <= time.Duration(workerproto.FileLinkMaxTTLSeconds)*time.Second
}

func (s *Server) previewFormats(ctx context.Context) map[string]engineFormats {
	catalog, ok := s.catalog.(previewCatalog)
	if !ok {
		return nil
	}
	pairs, err := catalog.PreviewFormats(ctx)
	if err != nil {
		return nil
	}
	result := make(map[string]engineFormats)
	for engine, formats := range pairs {
		if !s.previewBudgetFits(engine) {
			continue
		}
		f := engineFormats{}
		for _, p := range formats {
			if engine != "" && workerproto.PreviewEngine(convert.OperationRender, p.From, p.To) == engine {
				f.Pairs = append(f.Pairs, [2]string{p.From, p.To})
			}
		}
		if len(f.Pairs) > 0 {
			result[engine] = f
		}
	}
	return result
}
