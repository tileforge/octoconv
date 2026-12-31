package workflow

import (
	"github.com/tileforge/octoconv/internal/workerproto"
	"testing"
	"time"
)

func TestDataOperationsNotAdvertisedInWorkflows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ op, id, source, target string }{
		{"optimize", workerproto.OptimizeDocumentCapability, "pdf", "pdf"},
		{"optimize", workerproto.OptimizeImageCapability, "jpg", "jpg"},
		{"cutout", workerproto.CutoutCapability, "png", "png"},
		{"diagram", workerproto.DiagramCapability, "dot", "svg"},
		{"tabular", workerproto.TabularCapability, "csv", "xlsx"},
		{"searchable", workerproto.SearchableCapability, "pdf", "pdf"},
	} {
		t.Run(tc.op, func(t *testing.T) {
			engine := workerproto.DataEngine(tc.op)
			budgets := map[string]time.Duration{engine: time.Minute}
			if _, ok := stepEngine(tc.id, 1, &engine, tc.op, tc.source, tc.target, budgets); ok {
				t.Fatal("unclaimable workflow step")
			}
		})
	}
}
