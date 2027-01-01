package workerproto

import (
	"strings"
	"testing"
)

const testFingerprint = `{"schema_version":1,"volume_mm3":12000,"area_mm2":6400,"solids":1,"moments_mm2":[50,100,120],"holes":[{"diameter_mm":3,"depth_mm":9,"offset_mm":0}]}`

func TestFingerprintManifest(t *testing.T) {
	t.Parallel()
	raw := readPositiveFixture(t, "manifest-cad-fingerprint.json")
	m, err := parseManifest(raw)
	if err != nil || m.id != FingerprintCapability || m.version != 1 || m.legacyEngine != "cad" || len(m.formats) != 1 {
		t.Fatal(m, err)
	}
	if !dataAssignmentOK("fingerprint", "step", "json", nil, m.schema) ||
		dataAssignmentOK("fingerprint", "step", "json", []byte(`{"flag":"--extra"}`), m.schema) ||
		dataAssignmentOK("fingerprint", "step", "png", nil, m.schema) {
		t.Fatal("incorrect route or option handling")
	}
	for _, tc := range []struct{ from, to string }{
		{FingerprintCapability, RepairCapability}, {`"cad"`, `"image"`}, {`"version": 1`, `"version": 2`},
		{`"primary"`, `"report"`}, {`"max":1`, `"max":2`}, {`"step"`, `"iges"`}, {`"json"`, `"png"`},
		{`"additionalProperties":false`, `"additionalProperties":true`},
		{`"properties":{}`, `"properties":{"flag":{"type":"string"}}`},
	} {
		if _, err := parseManifest([]byte(strings.ReplaceAll(string(raw), tc.from, tc.to))); err == nil {
			t.Errorf("accepted %s", tc.to)
		}
	}
}

func TestFingerprintValidation(t *testing.T) {
	t.Parallel()
	raw := testFingerprint
	hole := `{"diameter_mm":3,"depth_mm":9,"offset_mm":0}`
	for _, tc := range []struct{ from, to string }{
		{`"schema_version":1`, `"schema_version":2`}, {`"area_mm2"`, `"Area_mm2"`}, {"12000", "1e999"},
		{"12000", "1.1e30"}, {"6400", "0"}, {"6400", "2e20"}, {`"solids":1`, `"solids":10001`},
		{`"solids":1`, `"solids":0`}, {`"solids":1`, `"solids":1,"solids":1`},
		{"50,100,120", "100,50,120"}, {"50,100,120", "1,2,3,4"}, {"50,100,120", "1,2"},
		{"50,100,120", "1,null,3"}, {"50,100,120", "0,1,2"}, {"50,100,120", "1,2,2e20"},
		{`"offset_mm":0`, `"offset_mm":-1`}, {`"offset_mm":0`, `"offset_mm":null`},
		{`"offset_mm":0`, `"offset_mm":0,"filename":"secret"`}, {`,"offset_mm":0`, ""},
		{`"depth_mm":9`, `"depth_mm":0`}, {`"diameter_mm":3`, `"diameter_mm":1.1e10`},
		{"[" + hole + "]", "null"}, {hole, strings.Repeat(hole+",", 256) + hole},
		{raw, raw + strings.Repeat(" ", MaxFingerprintOutput-len(raw)+1)},
	} {
		if _, err := ParseFingerprint([]byte(strings.Replace(raw, tc.from, tc.to, 1))); err == nil {
			t.Errorf("accepted mutation of %q", tc.from)
		}
	}
	for _, valid := range []string{raw, strings.Replace(raw, hole, "", 1),
		strings.Replace(raw, hole, strings.Repeat(hole+",", 255)+hole, 1),
		raw + strings.Repeat(" ", MaxFingerprintOutput-len(raw))} {
		if _, err := ParseFingerprint([]byte(valid)); err != nil {
			t.Fatal(err)
		}
	}
}
