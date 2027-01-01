package workerproto

import (
	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/jobs"
	"os"
	"strings"
	"testing"
)

func TestRepairManifest(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../cmd/standalone/manifests/manifest-cad-repair.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parseManifest(raw); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, from, to string }{
		{"identity", RepairCapability, CompareCapability}, {"format", `"from":"stl"`, `"from":"step"`}, {"version", `"version": 1`, `"version": 2`},
		{"missing report", `"role":"report"`, `"role":"preview"`}, {"extra input", `"role":"source","min":1,"max":1`, `"role":"source","min":1,"max":2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseManifest([]byte(strings.ReplaceAll(string(raw), tc.from, tc.to))); err == nil {
				t.Fatal("accepted invalid repair manifest")
			}
		})
	}
}

func TestRepairArtifacts(t *testing.T) {
	t.Parallel()
	hash := strings.Repeat("c", 64)
	a := completeArtifact{Role: "primary", Format: "stl", Ordinal: "0", ByteSize: "384", SHA256: hash, ContentType: convert.MIMEType("stl")}
	r := completeArtifact{Role: "report", Format: "json", Ordinal: "1", ByteSize: "600", SHA256: hash, ContentType: convert.MIMEType("json")}
	role, err := claimSecondaryOutputRole(t.Context(), nil, "cad", RepairCapability, 1)
	if err != nil || role != jobs.OutputRoleReport {
		t.Fatal(role, err)
	}
	if _, ok := matchCompleteArtifacts(role, []completeArtifact{a}, "stl", 1024); ok {
		t.Fatal("report required")
	}
	if out, ok := matchCompleteArtifacts(role, []completeArtifact{r, a}, "stl", 1024); !ok || out[0].Format != "stl" {
		t.Fatal("valid output")
	}
}
