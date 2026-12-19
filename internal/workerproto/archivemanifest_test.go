package workerproto

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestArchiveManifestParameterModes(t *testing.T) {
	var doc struct {
		Capabilities []struct {
			ParameterSchema json.RawMessage `json:"parameter_schema"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(archiveClaimManifest(t), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Capabilities) != 1 {
		t.Fatal("expected one capability")
	}
	schema := doc.Capabilities[0].ParameterSchema
	unpack := `{"phase":"unpack","pair_capability_id":"octoconv.convert.image","pair_capability_version":1,"pair_engine":"image","source":"png","target":"webp","operation":"convert","opts":{},"entries":[{"name":"a.png"}],"next":0}`
	for _, tc := range []struct {
		name string
		raw string
		valid bool
	}{
		{"pack", `{"paths":["a.txt"]}`, true},
		{"missing", `{}`, false},
		{"empty", `{"paths":[]}`, false},
		{"null", `{"paths":null}`, false},
		{"wrong item", `{"paths":[42]}`, false},
		{"extra", `{"paths":["a"],"extra":true}`, false},
		{"unpack", `{"archive_extraction":` + unpack + `}`, true},
		{"both", `{"paths":["a"],"archive_extraction":` + unpack + `}`, false},
		{"incomplete unpack", `{"archive_extraction":{}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var instance any
			if err := json.Unmarshal([]byte(tc.raw), &instance); err != nil {
				t.Fatal(err)
			}
			if err := ValidateParameters(schema, instance); (err == nil) != tc.valid {
				t.Fatalf("valid=%v: %v", tc.valid, err)
			}
		})
	}
	for _, n := range []int{1, 32, 33} {
		paths := make([]string, n)
		for i := range paths {
			paths[i] = fmt.Sprintf("%d.txt", i)
		}
		raw, err := json.Marshal(map[string]any{"paths": paths})
		if err != nil {
			t.Fatal(err)
		}
		var instance any
		if err := json.Unmarshal(raw, &instance); err != nil {
			t.Fatal(err)
		}
		if err := ValidateParameters(schema, instance); (err == nil) != (n <= 32) {
			t.Fatalf("paths=%d: %v", n, err)
		}
	}
}
