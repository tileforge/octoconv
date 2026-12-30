package workerproto

import (
	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/jobs"
	"os"
	"strings"
	"testing"
)

func TestDrawingManifest(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../cmd/standalone/manifests/manifest-cad-drawing.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parseManifest(raw); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, from, to string }{
		{"wrong source", `"from":"step"`, `"from":"dxf"`},
		{"wrong target", `"to":"pdf"`, `"to":"glb"`},
		{"missing report", `"role":"report"`, `"role":"preview"`},
		{"wrong worker", DrawingCapability, RepairCapability},
		{"multiple files", `"role":"source","min":1,"max":1`, `"role":"source","min":1,"max":2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseManifest([]byte(strings.ReplaceAll(string(raw), tc.from, tc.to))); err == nil {
				t.Fatal("accepted invalid drawing manifest")
			}
		})
	}
}

func TestDrawingArtifacts(t *testing.T) {
	t.Parallel()
	hash := strings.Repeat("c", 64)
	a := completeArtifact{Role: "primary", Format: "pdf", Ordinal: "0", ByteSize: "384", SHA256: hash, ContentType: convert.MIMEType("pdf")}
	r := completeArtifact{Role: "report", Format: "json", Ordinal: "1", ByteSize: "600", SHA256: hash, ContentType: convert.MIMEType("json")}
	role, err := claimSecondaryOutputRole(t.Context(), nil, "cad", DrawingCapability, 1)
	if err != nil || role != jobs.OutputRoleReport {
		t.Fatal(role, err)
	}
	if _, ok := matchCompleteArtifacts(role, []completeArtifact{a}, "pdf", 1024); ok {
		t.Fatal("report required")
	}
	if out, ok := matchCompleteArtifacts(role, []completeArtifact{r, a}, "pdf", 1024); !ok || out[0].Format != "pdf" {
		t.Fatal("valid output")
	}
}

func TestDrawingOutputLimit(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"pdf", "svg"} {
		t.Run(target, func(t *testing.T) {
			if limit := jobOutputLimit(DrawingOperation, convert.EngineCAD, target); limit != 16<<20 {
				t.Fatalf("drawing limit %d", limit)
			}
			if limit := jobOutputLimit(convert.OperationConvert, convert.EngineCAD, target); limit != protocolOutputLimit(convert.EngineCAD, target) {
				t.Fatalf("ordinary conversion limit changed to %d", limit)
			}
		})
	}
}
