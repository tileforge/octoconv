package workflow

import (
	"testing"
	"time"

	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestDataOperationsNotAdvertisedInWorkflows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ op, id, source, target string }{
		{"optimize", workerproto.OptimizeAVCapability, "mp4", "mp4"},
		{"optimize", workerproto.OptimizeDocumentCapability, "pdf", "pdf"},
		{"optimize", workerproto.OptimizeImageCapability, "jpg", "jpg"},
		{"cutout", workerproto.CutoutCapability, "png", "png"},
		{"diagram", workerproto.DiagramCapability, "dot", "svg"},
		{"tabular", workerproto.TabularCapability, "csv", "xlsx"},
		{"searchable", workerproto.SearchableCapability, "pdf", "pdf"},
	} {
		t.Run(tc.op+"/"+tc.source, func(t *testing.T) {
			engine := workerproto.DataRoute(tc.op, tc.source, tc.target)
			if engine == "" {
				t.Fatalf("invalid fixture for %s %s -> %s", tc.op, tc.source, tc.target)
			}
			budgets := map[string]time.Duration{engine: time.Minute}
			if _, ok := stepEngine(tc.id, 1, &engine, tc.op, tc.source, tc.target, budgets); ok {
				t.Fatal("unclaimable workflow step")
			}
		})
	}
}
