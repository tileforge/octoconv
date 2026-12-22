package api

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestDailyCapSchemaMatchesAPI(t *testing.T) {
	raw, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(openAPIString(t, doc, "components", "schemas", "DailyCap", "pattern"))
	const maxValue = "9223372036854775807"
	cases := []string{"", "0", "00", "1", "-1", "+1", "1.1", "1e4", "999999999999999999", "1000000000000000000", maxValue, "9223372036854775808", "9999999999999999999", "10000000000000000000"}
	for i := range maxValue {
		for d := 0; d <= 9; d++ {
			for _, end := range []string{"0", "9"} {
				cases = append(cases, maxValue[:i]+strconv.Itoa(d)+strings.Repeat(end, len(maxValue)-i-1))
			}
		}
	}
	for _, raw := range cases {
		if _, ok := parseCap(&raw); pattern.MatchString(raw) != ok {
			t.Errorf("DailyCap mismatch at %q", raw)
		}
	}
}
