package workerproto

import (
	"os"
	"strings"
	"testing"
)

func TestTemplateManifest(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../cmd/standalone/manifests/manifest-document-template.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parseManifest(raw); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, old, next string }{
		{name: "legacy", old: TemplateCapability, next: "octoconv.convert.document"},
		{name: "minimum", old: `"min":2`, next: `"min":1`},
		{name: "maximum", old: `"max":14`, next: `"max":32`},
		{name: "output", old: `"to":"pdf"`, next: `"to":"html"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseManifest([]byte(strings.Replace(string(raw), tc.old, tc.next, 1))); err == nil {
				t.Fatal("invalid manifest")
			}
		})
	}
	port, ok := orderedPort(TemplateCapability, 1, "document")
	rows := []storedJobInput{{Key: "a", Format: "docx"}, {Ordinal: 1, Key: "b", Format: "json"}, {Ordinal: 2, Key: "c", Format: "jpg", Filename: "Photo.JPEG"}}
	if !ok || !port.accepts(rows) {
		t.Fatal("rejected valid inputs")
	}
	rows[1].Format = "docx"
	if port.accepts(rows) {
		t.Fatal("accepted second DOCX")
	}
}
