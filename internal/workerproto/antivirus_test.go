package workerproto

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAntivirusManifest(t *testing.T) {
	t.Parallel()
	manifest, err := os.ReadFile("../../cmd/standalone/manifests/manifest-antivirus.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseManifest(manifest); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ name, from, to string }{
		{name: "version", from: `"version": 1`, to: `"version": 2`},
		{name: "client operation", from: `"scan"`, to: `"convert"`},
		{name: "role", from: AntivirusCapability, to: "octoconv.scan.other"},
		{name: "destination", from: `"to":"json"`, to: `"to":"pdf"`},
		{name: "multiple sources", from: `"max": 1`, to: `"max": 10`},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := strings.Replace(string(manifest), test.from, test.to, 1)
			if _, err := parseManifest([]byte(raw)); err == nil {
				t.Fatal("invalid manifest accepted")
			}
		})
	}
}

func TestAntivirusIndependentBudget(t *testing.T) {
	t.Parallel()
	h := &Handler{imageAttemptBudget: 5 * time.Second}
	raw, fallback := h.attemptBudgetArgs()
	var budgets map[string]int64
	if err := json.Unmarshal([]byte(raw), &budgets); err != nil {
		t.Fatal(err)
	}
	if fallback != 5 || budgets["antivirus"] != ScanAttemptSeconds || budgets["antivirus"] <= 5 {
		t.Fatalf("budgets %s with fallback %d", raw, fallback)
	}
}
