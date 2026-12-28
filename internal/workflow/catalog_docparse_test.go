package workflow

import (
	"testing"
	"time"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestDocParseWorkflowCatalog(t *testing.T) {
	document := convert.EngineDocument
	for _, tt := range []struct {
		name   string
		id     string
		target string
		legacy *string
		budget time.Duration
		ok     bool
	}{
		{"markdown", workerproto.DocParseCapability, "md", nil, 5 * time.Minute, true},
		{"structure", workerproto.DocParseCapability, "json", nil, 5 * time.Minute, true},
		{"unrelated", "other.worker", "md", &document, 5 * time.Minute, false},
		{"wrong format", workerproto.DocParseCapability, "txt", nil, 5 * time.Minute, false},
		{"legacy", workerproto.DocParseCapability, "md", &document, 5 * time.Minute, false},
		{"default budget", workerproto.DocParseCapability, "md", nil, 0, true},
		{"negative budget", workerproto.DocParseCapability, "md", nil, -time.Second, true},
		{"over budget", workerproto.DocParseCapability, "md", nil, time.Hour, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			engine, ok := stepEngine(
				tt.id,
				1,
				tt.legacy,
				convert.OperationConvert,
				"pdf",
				tt.target,
				map[string]time.Duration{document: tt.budget},
			)
			if ok != tt.ok || ok && engine != document {
				t.Fatalf("got %q, %t", engine, ok)
			}
		})
	}
}
