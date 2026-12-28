package workerproto

import (
	"os"
	"strings"
	"testing"
)

func TestDocParseContract(t *testing.T) {
	b, err := os.ReadFile("../../cmd/standalone/manifests/manifest-docparse.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parseManifest(b); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ from, to string }{
		{DocParseCapability, "octoconv.convert.custom"},
		{`"version": 1`, `"version": 2`},
		{`"to": "md"`, `"to": "html"`},
		{`"from": "pdf"`, `"from": "docx"`},
		{`"min": 1`, `"min": 0`},
		{`"primary"`, `"preview"`},
		{`"source"`, `"primary"`},
		{`"client_operation": "convert"`, `"client_operation": "render"`},
	} {
		if _, err = parseManifest([]byte(strings.Replace(string(b), tc.from, tc.to, 1))); err == nil {
			t.Errorf("accepted %q", tc.to)
		}
	}
}
