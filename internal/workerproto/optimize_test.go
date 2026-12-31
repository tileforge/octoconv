package workerproto

import (
	"os"
	"strings"
	"testing"

	"github.com/tileforge/octoconv/internal/convert"
)

func TestOptimizeManifestRoutes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		engine, id, other string
		count             int
	}{
		{"image", OptimizeImageCapability, "pdf", 3},
		{"document", OptimizeDocumentCapability, "png", 1},
	} {
		buf, err := os.ReadFile("../../cmd/standalone/manifests/manifest-" + tc.engine + "-optimize.json")
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := parseManifest(buf)
		if err != nil {
			t.Fatal(err)
		}
		if parsed.id != tc.id || parsed.legacyEngine != tc.engine || len(parsed.formats) != tc.count {
			t.Fatal(parsed)
		}
		m := Match{CapabilityID: parsed.id, CapabilityVersion: parsed.version, LegacyOperation: parsed.legacyOp, ClientOperation: parsed.clientOperation, LegacyEngine: parsed.legacyEngine}
		for _, p := range parsed.formats {
			if !m.MatchesDataPair(OptimizeOperation, p.source, p.target) {
				t.Fatal(p)
			}
		}
		first := parsed.formats[0].source
		if _, err := parseManifest([]byte(strings.ReplaceAll(string(buf), `"`+first+`"`, `"`+tc.other+`"`))); err == nil {
			t.Fatal("accepted a foreign pair")
		}
		if m.MatchesDataPair(OptimizeOperation, tc.other, tc.other) {
			t.Fatal("cross-engine match")
		}
	}
	if DataRoute(OptimizeOperation, "pdf", "pdf") != convert.EngineDocument || DataRoute(OptimizeOperation, "png", "webp") != "" {
		t.Error("unexpected optimize route")
	}
}
func TestOptimizeParameters(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		source, raw string
		want        bool
	}{
		{"jpg", `{}`, true}, {"pdf", `{"mode":"lossless"}`, true}, {"webp", `{"mode":"lossy"}`, true},
		{"jpg", `{"quality":1,"mode":"lossy"}`, true}, {"webp", `{"mode":"lossy","quality":100}`, true},
		{"png", `{"mode":"lossless"}`, true}, {"pdf", `{"mode":"lossy"}`, true},
		{"jpg", `{"quality":80}`, false}, {"jpg", `{"mode":"lossless","quality":80}`, false},
		{"jpg", `{"mode":"lossy","quality":1.2}`, false}, {"jpg", `{"mode":"lossy","quality":0}`, false},
		{"jpg", `{"mode":"lossy","quality":101}`, false}, {"webp", `{"mode":"lossy","quality":"80"}`, false},
		{"jpg", `{"mode":"lossy","mode":"lossless"}`, false}, {"png", `{"mode":"lossy"}`, false},
		{"pdf", `{"mode":"lossy","quality":80}`, false}, {"pdf", `{"mode":null}`, false},
		{"pdf", `{"flags":"--replace-input"}`, false}, {"png", `{"mode":"auto"}`, false}, {"mp4", `{}`, false},
	} {
		if got := ValidDataOptions(OptimizeOperation, test.source, test.source, []byte(test.raw)); got != test.want {
			t.Errorf("%s %s: got %t", test.source, test.raw, got)
		}
	}
}
