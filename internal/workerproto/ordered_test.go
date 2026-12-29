package workerproto

import (
	"os"
	"strings"
	"testing"
)

func TestPDFManifest(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../cmd/standalone/manifests/manifest-document-pdf.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseManifest(data); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, old, next string }{
		{name: "engine", old: `"engine": "document"`, next: `"engine": "av"`},
		{name: "id", old: PDFCapability, next: "octoconv.convert.document"},
		{name: "cardinality", old: `"max": 32`, next: `"max": 1`},
		{name: "direction", old: `"from": "pdf"`, next: `"from": "png"`},
		{name: "version", old: `"version": 1`, next: `"version": 2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(string(data), tc.old, tc.next, 1)
			if _, err := parseManifest([]byte(raw)); err == nil {
				t.Fatal("invalid manifest accepted")
			}
		})
	}
}

func TestOrderedSourceRows(t *testing.T) {
	t.Parallel()
	port, ok := orderedPort(PDFCapability, 1, "document")
	if !ok {
		t.Fatal("ordered port unavailable")
	}
	first := storedJobInput{Key: "a", Format: "pdf"}
	next := storedJobInput{Ordinal: 1, Key: "b", Format: "pdf"}
	if !port.accepts([]storedJobInput{first, next}) {
		t.Fatal("ordered inputs refused")
	}
	for _, tc := range []struct {
		name string
		rows []storedJobInput
	}{
		{name: "none", rows: []storedJobInput{}},
		{name: "reversed", rows: []storedJobInput{next, first}},
		{name: "duplicate", rows: []storedJobInput{first, first}},
		{name: "missing", rows: []storedJobInput{first, {Ordinal: 1, Format: "pdf"}}},
		{name: "mixed", rows: []storedJobInput{first, {Ordinal: 1, Format: "docx", Key: "a"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if port.accepts(tc.rows) {
				t.Fatal("invalid source set accepted")
			}
		})
	}
}
