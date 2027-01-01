package workerproto

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/tileforge/octoconv/internal/jobs"
)

func TestArchiveManifestParameterModes(t *testing.T) {
	m, err := parseManifest(archiveClaimManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	if m.id != "octoconv.archive.zip" || m.version != 1 || m.clientOperation != "archive" ||
		m.legacyOp != "archive" || m.legacyEngine != "archive" ||
		!slices.Equal(m.formats, []storedFormat{{source: "files", target: "zip"}}) {
		t.Fatal("expected only the v1 files to zip archive operation")
	}
	if !slices.Equal(m.ports, []storedPort{
		{direction: "input", role: "source", min: 1, max: jobs.MaxInputParts},
		{direction: "output", role: "primary", min: 1, max: jobs.MaxInputParts},
	}) {
		t.Fatalf("archive ports: %+v", m.ports)
	}

	check := func(name string, params map[string]any, valid bool) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			var instance any
			if err := json.Unmarshal(mustJSON(t, params), &instance); err != nil {
				t.Fatal(err)
			}
			if err := ValidateParameters(m.schema, instance); (err == nil) != valid {
				t.Fatalf("want valid=%v for %v: %v", valid, params, err)
			}
		})
	}
	paths := []string{"a.txt"}
	ex := map[string]any{
		"phase": "unpack", "pair_capability_id": "octoconv.convert.image",
		"pair_capability_version": 1, "pair_engine": "image",
		"source": "png", "target": "webp", "operation": "convert", "opts": map[string]any{},
		"entries": []map[string]string{{"name": "a.png"}}, "next": 0,
	}
	check("pack", map[string]any{"paths": paths}, true)
	check("missing", map[string]any{}, false)
	check("null", map[string]any{"paths": nil}, false)
	check("wrong item", map[string]any{"paths": []int{42}}, false)
	check("extra", map[string]any{"paths": paths, "extra": true}, false)
	check("unpack", map[string]any{"archive_extraction": ex}, true)
	check("both", map[string]any{"paths": paths, "archive_extraction": ex}, false)
	check("incomplete unpack", map[string]any{"archive_extraction": map[string]any{}}, false)
	check("extra unpack", map[string]any{"archive_extraction": ex, "extra": true}, false)
	for key := range ex {
		partial := maps.Clone(ex)
		delete(partial, key)
		check("missing "+key, map[string]any{"archive_extraction": partial}, false)
	}
	for key, value := range map[string]any{
		"phase": "convert", "pair_capability_id": "", "pair_capability_version": 0,
		"pair_engine": "", "source": "", "target": "", "operation": "archive",
		"opts": nil, "entries": []map[string]string{{"name": ""}}, "next": 1, "extra": true,
	} {
		bad := maps.Clone(ex)
		bad[key] = value
		check("bad "+key, map[string]any{"archive_extraction": bad}, false)
	}
	for _, n := range []int{0, 1, 32, 33} {
		paths := make([]string, n)
		entries := make([]map[string]string, n)
		for i := range paths {
			paths[i] = fmt.Sprintf("%d.png", i)
			entries[i] = map[string]string{"name": paths[i]}
		}
		valid := n >= 1 && n <= jobs.MaxInputParts
		check(fmt.Sprintf("paths=%d", n), map[string]any{"paths": paths}, valid)
		ex["entries"] = entries
		check(fmt.Sprintf("entries=%d", n), map[string]any{"archive_extraction": ex}, valid)
	}
}
