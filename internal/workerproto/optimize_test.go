package workerproto

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/tileforge/octoconv/internal/convert"
)

func optimizeManifest(t *testing.T, engine string) []byte {
	t.Helper()
	manifest, err := os.ReadFile("../../cmd/standalone/manifests/manifest-" + engine + "-optimize.json")
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func TestOptimizeManifestRoutes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		engine, id, other string
		count             int
	}{
		{"av", OptimizeAVCapability, "jpg", 7},
		{"image", OptimizeImageCapability, "pdf", 3},
		{"document", OptimizeDocumentCapability, "png", 1},
	} {
		buf := optimizeManifest(t, tc.engine)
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
		{"pdf", `{"flags":"--replace-input"}`, false}, {"png", `{"mode":"auto"}`, false}, {"mp4", `{}`, true},
	} {
		if got := ValidDataOptions(OptimizeOperation, test.source, test.source, []byte(test.raw)); got != test.want {
			t.Errorf("%s %s: got %t", test.source, test.raw, got)
		}
	}
}

func TestOptimizeArtifactLimits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, engine string
		limit        int64
	}{
		{"jpg", "image", 100 << 20}, {"pdf", "document", 100 << 20},
		{"mp4", "av", 2 << 30}, {"mov", "av", 2 << 30}, {"mkv", "av", 2 << 30}, {"webm", "av", 2 << 30},
		{"mp3", "av", 2 << 30}, {"m4a", "av", 2 << 30}, {"ogg", "av", 2 << 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			maxOut := jobOutputLimit(OptimizeOperation, tc.engine, tc.name)
			if maxOut != tc.limit {
				t.Fatalf("limit = %d, want %d", maxOut, tc.limit)
			}
			artifact := completeArtifact{Role: "primary", Ordinal: "0", Format: tc.name, ContentType: convert.MIMEType(tc.name), ByteSize: json.Number(strconv.FormatInt(maxOut, 10)), SHA256: strings.Repeat("a", 64)}
			if !primaryArtifactMatches(artifact, tc.name, maxOut) {
				t.Fatal("rejected at limit")
			}
			if primaryArtifactMatches(artifact, tc.name, maxOut-1) {
				t.Fatal("accepted over limit")
			}
			artifact.ContentType = "text/plain"
			if primaryArtifactMatches(artifact, tc.name, maxOut) {
				t.Fatal("accepted wrong MIME type")
			}
		})
	}
}

func TestOptimizeMediaOptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, format, raw string
		valid             bool
	}{
		{"remux", "mp4", `{}`, true},
		{"explicit lossless", "ogg", `{"mode":"lossless"}`, true},
		{"default level", "mp3", `{"mode":"lossy"}`, true},
		{"light", "webm", `{"mode":"lossy","level":"light"}`, true},
		{"balanced", "m4a", `{"mode":"lossy","level":"balanced"}`, true},
		{"strong", "mov", `{"mode":"lossy","level":"strong"}`, true},
		{"implicit loss", "mkv", `{"level":"strong"}`, false},
		{"lossless level", "mp3", `{"mode":"lossless","level":"balanced"}`, false},
		{"numeric level", "mp3", `{"mode":"lossy","level":1}`, false},
		{"null level", "mp3", `{"mode":"lossy","level":null}`, false},
		{"invalid level", "mp3", `{"mode":"lossy","level":"high"}`, false},
		{"quality", "mp4", `{"mode":"lossy","quality":80}`, false},
		{"flags", "mp4", `{"mode":"lossy","flags":"-an"}`, false},
		{"duplicate", "mp4", `{"mode":"lossy","level":"light","level":"strong"}`, false},
		{"wrong mode", "webm", `{"mode":"auto"}`, false},
		{"photo level", "jpg", `{"mode":"lossy","level":"light"}`, false},
		{"pdf level", "pdf", `{"mode":"lossy","level":"strong"}`, false},
		{"excluded wav", "wav", `{}`, false}, {"excluded avi", "avi", `{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if dataAssignmentOK(OptimizeOperation, tc.format, tc.format, []byte(tc.raw), []byte("{}")) != tc.valid {
				t.Fatalf("unexpected decision for %s %s", tc.format, tc.raw)
			}
		})
	}
}

func TestOptimizeAVManifestSchema(t *testing.T) {
	t.Parallel()
	manifest := optimizeManifest(t, "av")
	for _, tc := range []struct{ name, before, after string }{
		{"wrong engine", `"av"`, `"audio"`},
		{"wrong version", `"version": 1`, `"version": 2`},
		{"missing level", `"strong"`, `"heavy"`},
		{"extra source", `"max": 1`, `"max": 2`},
		{"extra output", `"primary"`, `"report"`},
		{"cross container", `"to": "mp4"`, `"to": "mov"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := strings.Replace(string(manifest), tc.before, tc.after, 1)
			if _, err := parseManifest([]byte(invalid)); err == nil {
				t.Fatal("invalid manifest accepted")
			}
		})
	}
}
