package antivirus

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCheckReport(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	valid := map[string]any{"verdict": Clean, "digest": "expected", "engine": "clamav", "engine_version": "1.4.6",
		"database_version": 42, "database_updated_at": now, "checked_at": now}
	for _, tc := range []struct {
		name, key string
		value     any
		pass      bool
	}{
		{name: "complete", key: "cached", value: true, pass: true},
		{name: "changed input", key: "digest", value: "wrong"},
		{name: "stale", key: "database_updated_at", value: now.Add(-96 * time.Hour)},
		{name: "missing version", key: "database_version", value: 0},
		{name: "inconsistent", key: "signature", value: "test"},
		{name: "unrecognised", key: "verdict", value: "OK"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := map[string]any{}
			for k, v := range valid {
				raw[k] = v
			}
			raw[tc.key] = tc.value
			data, err := json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			r, ok := checkReport(data, "expected")
			if (ok && r.Verdict == Clean) != tc.pass {
				t.Fatalf("got %+v", r)
			}
		})
	}
}
