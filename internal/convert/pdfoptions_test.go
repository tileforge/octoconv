package convert

import "testing"

func TestParsePDFOptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, raw, target string
		count             int
		valid             bool
	}{
		{name: "merge", raw: `{"action":"merge"}`, target: "pdf", count: 2, valid: true},
		{name: "one input", raw: `{"action":"merge"}`, target: "pdf", count: 1},
		{name: "too many inputs", raw: `{"action":"merge"}`, target: "pdf", count: 33},
		{name: "extract", raw: `{"action":"extract","pages":"1,3-5"}`, target: "pdf", count: 1, valid: true},
		{name: "missing range", raw: `{"action":"extract"}`, target: "pdf", count: 1},
		{name: "rotation", raw: `{"action":"rotate","angle":270}`, target: "pdf", count: 1, valid: true},
		{name: "no rotation", raw: `{"action":"rotate"}`, target: "pdf", count: 1},
		{name: "wrong angle", raw: `{"action":"rotate","angle":45}`, target: "pdf", count: 1},
		{name: "split", raw: `{"action":"split"}`, target: "zip", count: 1, valid: true},
		{name: "zip size", raw: `{"action":"split","pages":"1-201"}`, target: "zip", count: 1},
		{name: "wrong output", raw: `{"action":"split"}`, target: "pdf", count: 1},
		{name: "unknown", raw: `{"action":"merge","command":"extra"}`, target: "pdf", count: 2},
		{name: "mixed", raw: `{"action":"rotate","angle":90}`, target: "pdf", count: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParsePDFOptions([]byte(tc.raw), tc.target, tc.count)
			if (err == nil) != tc.valid {
				t.Fatalf("got %v", err)
			}
		})
	}
}
func TestPDFPageNumbers(t *testing.T) {
	t.Parallel()
	for _, pages := range []string{"1-0", "0", "1,2,2", "1-4,3", "2,1", "2,5", "3-", "1:2", "1,,2", "1-100000000000000", "-2", "01", "1 2"} {
		t.Run(pages, func(t *testing.T) {
			if _, err := (PDFOptions{Pages: pages}).PageNumbers(4); err == nil {
				t.Fatal("accepted invalid range")
			}
		})
	}
}
