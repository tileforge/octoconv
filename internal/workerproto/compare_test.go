package workerproto

import (
	"os"
	"strings"
	"testing"

	"github.com/tileforge/octoconv/internal/convert"
)

func TestCompareManifest(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../cmd/standalone/manifests/manifest-cad-diff.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parseManifest(raw); err != nil {
		t.Fatal(err)
	}
	for old, next := range map[string]string{CompareCapability: "octoconv.convert.cad", `"min":2`: `"min":1`, `"to":"glb"`: `"to":"png"`, `"from":"step"`: `"from":"iges"`, `"preview"`: `"report"`, `"version": 1`: `"version": 2`} {
		if _, err := parseManifest([]byte(strings.Replace(string(raw), old, next, 1))); err == nil {
			t.Errorf("accepted %s", old)
		}
	}
	port, ok := orderedPort(CompareCapability, 1, convert.EngineCAD)
	rows := []storedJobInput{{Key: "a", Format: "step"}, {Key: "b", Ordinal: 1, Format: "step"}}
	if !ok || !port.accepts(rows) || port.accepts(rows[:1]) {
		t.Fatal("input count")
	}
	rows[1].Ordinal = 0
	if port.accepts(rows) {
		t.Fatal("duplicate ordinal")
	}
	for _, raw := range []string{`{"align":false}`, `{}`, `{"align":true}`} {
		if !ValidCompareOptions([]byte(raw)) {
			t.Error(raw)
		}
	}
	for _, raw := range []string{`null`, `{"align":null}`, `{"align":"true"}`, `{"align":true,"align":false}`, `{"rotation":1}`} {
		if ValidCompareOptions([]byte(raw)) {
			t.Error(raw)
		}
	}
}

func TestCompareArtifacts(t *testing.T) {
	t.Parallel()
	sum := strings.Repeat("a", 64)
	glb := completeArtifact{Role: "primary", Ordinal: "0", Format: "glb", ContentType: convert.MIMEType("glb"), SHA256: sum, ByteSize: "256"}
	report := completeArtifact{Role: "report", Ordinal: "1", Format: "json", ContentType: convert.MIMEType("json"), SHA256: sum, ByteSize: "256"}
	png := completeArtifact{Role: "preview", Ordinal: "2", Format: "png", ContentType: convert.MIMEType("png"), SHA256: sum, ByteSize: "256"}
	if parts, ok := matchCompareArtifacts([]completeArtifact{png, glb, report}, 1024); !ok || parts[0].Role != "primary" || parts[2].Role != "preview" {
		t.Fatal("valid diff")
	}
	large := png
	large.ByteSize = "1025"
	for _, bad := range [][]completeArtifact{{glb}, {glb, report}, {glb, png, png}, {glb, report, large}, {glb, report, png, png}} {
		if _, ok := matchCompareArtifacts(bad, 1024); ok {
			t.Error("accepted invalid diff")
		}
	}
}
