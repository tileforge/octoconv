package workerproto

import (
	"os"
	"strings"
	"testing"
)

func TestDataManifests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, op, id string
		pairs        int
	}{
		{"image-cutout", CutoutOperation, CutoutCapability, 6},
		{"diagram", DiagramOperation, DiagramCapability, 6},
		{"tabular", TabularOperation, TabularCapability, 12},
		{"ocr-searchable", SearchableOperation, SearchableCapability, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile("../../cmd/standalone/manifests/manifest-" + tc.name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			m, err := parseManifest(raw)
			if err != nil || m.id != tc.id || m.legacyEngine != DataEngine(tc.op) || len(m.formats) != tc.pairs {
				t.Fatalf("%+v %v", m, err)
			}
			for _, pair := range m.formats {
				if !DataPair(tc.op, pair.source, pair.target) {
					t.Error(pair)
				}
			}
			if _, err := parseManifest([]byte(strings.ReplaceAll(string(raw), tc.id, "octoconv.convert.document"))); err == nil {
				t.Error("unrelated worker accepted")
			}
		})
	}
	if jobOutputLimit(CutoutOperation, "image", "png") > MaxCutoutOutput {
		t.Fatal("cutout output too large")
	}
	if jobOutputLimit(DiagramOperation, "document", "svg") != 8<<20 || jobOutputLimit(DiagramOperation, "document", "png") != 16<<20 {
		t.Fatal("incorrect diagram limits")
	}
	if jobOutputLimit(TabularOperation, "document", "xlsx") != 32<<20 {
		t.Fatal("incorrect table limit")
	}
}

func TestDataOptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, op, in, out, opts string
		valid                   bool
	}{
		{"original size", "cutout", "png", "png", `{}`, true},
		{"custom background", "cutout", "jpg", "webp", `{"background":"#2A95dc"}`, true},
		{"no alpha source", "cutout", "jpg", "png", `{"background":"transparent"}`, true},
		{"white", "cutout", "webp", "webp", `{"background":"white"}`, true},
		{"duplicate value", "cutout", "png", "png", `{"background":"white","background":"white"}`, false},
		{"not a color", "cutout", "png", "png", `{"background":"#fff"}`, false},
		{"unknown option", "cutout", "jpg", "png", `{"scale":2}`, false},
		{"invalid format", "cutout", "jpg", "jpg", `{}`, false},
		{"transparent SVG", "diagram", "mmd", "svg", `{"background":"transparent"}`, true},
		{"scaled PNG", "diagram", "dot", "png", `{"scale":2}`, true},
		{"invalid source", "diagram", "txt", "png", `{}`, false},
		{"invalid target", "diagram", "puml", "pdf", `{}`, false},
		{"vector scale", "diagram", "puml", "svg", `{"scale":2}`, false},
		{"scale limit", "diagram", "puml", "png", `{"scale":4}`, false},
		{"duplicate", "diagram", "puml", "png", `{"scale":1,"scale":2}`, false},
		{"unknown parameter", "diagram", "mmd", "png", `{"theme":"dark"}`, false},
		{"sheet", "tabular", "xlsx", "json", `{"sheet":"Детали"}`, true},
		{"empty name", "tabular", "xlsx", "json", `{"sheet":""}`, false},
		{"null sheet", "tabular", "xlsx", "csv", `{"sheet":null}`, false},
		{"wrong input", "tabular", "csv", "json", `{"sheet":"bad"}`, false},
		{"unrelated delimiter", "tabular", "xlsx", "json", `{"delimiter":"tab"}`, false},
		{"duplicate", "tabular", "csv", "json", `{"delimiter":"comma","delimiter":"tab"}`, false},
		{"same", "tabular", "csv", "csv", `{}`, false},
		{"defaults", "searchable", "pdf", "pdf", `{}`, true},
		{"bilingual", "searchable", "tiff", "pdf", `{"language":"eng+rus"}`, true},
		{"unsupported", "searchable", "jpg", "pdf", `{"language":"deu"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ValidDataOptions(tc.op, tc.in, tc.out, []byte(tc.opts)) != tc.valid {
				t.Fatal(tc.opts)
			}
		})
	}
}

func TestDataAssignmentHonorsReapproval(t *testing.T) {
	t.Parallel()
	schema := []byte(`{"type":"object","properties":{"sheet":{"enum":["Data"]}}}`)
	if dataAssignmentOK("tabular", "xlsx", "json", []byte(`{"sheet":"Finance"}`), schema) {
		t.Fatal("rejected sheet accepted")
	}
	if !dataAssignmentOK("tabular", "xlsx", "json", []byte(`{"sheet":"Data"}`), schema) {
		t.Fatal("approved sheet rejected")
	}
	if !dataAssignmentOK("tabular", "xlsx", "json", nil, schema) {
		t.Fatal("default options rejected")
	}
}
