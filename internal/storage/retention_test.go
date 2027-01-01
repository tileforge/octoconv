package storage

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/minio/minio-go/v7"
)

func TestPrefixRetention(t *testing.T) {
	for _, days := range [][2]int{{1, 31}, {90, 0}, {0, 7}, {0, 0}} {
		cfg := retentionRules(days[0], days[1])
		u, r, err := readRules(cfg)
		if err != nil || u != days[0] || r != days[1] {
			t.Fatalf("round trip returned %d %d %v", u, r, err)
		}
		rules := cfg.Rules
		if len(rules) != 2 {
			t.Fatal("rule count")
		}
		for i, k := range []string{"uploads", "results"} {
			r := rules[i]
			if r.ID != "octoconv-"+k+"-ttl" || r.RuleFilter.Prefix != k+"/" || (r.Status == "Disabled") != (days[i] == 0) || int(r.Expiration.Days) != max(1, days[i]) {
				t.Fatalf("invalid rule %+v", r)
			}
		}
	}
}

func TestStorageRejectsForeignRules(t *testing.T) {
	cfg := retentionRules(1, 14)
	cfg.Rules[0].ID = "other"
	if _, _, err := readRules(cfg); err == nil {
		t.Fatal("unexpected rule accepted")
	}
	cfg = retentionRules(1, 14)
	cfg.Rules[1] = cfg.Rules[0]
	if _, _, err := readRules(cfg); err == nil {
		t.Fatal("duplicate rule accepted")
	}
}

func TestStorageSamples(t *testing.T) {
	list := make([]minio.ObjectInfo, sampleLimit+1)
	list[0].Size = 1 << 54
	list[1].Size = 43
	for _, n := range []int{0, 2, sampleLimit, sampleLimit + 1} {
		got, err := countObjects(t.Context(), slices.Values(list[:n]))
		if err != nil || got.Objects != min(n, sampleLimit) || got.Partial != (n > sampleLimit) || n > 0 && got.Bytes != (1<<54)+43 {
			t.Fatalf("wrong total %+v %v", got, err)
		}
	}
	list[1].Err = errors.New("failed listing")
	if _, err := countObjects(t.Context(), slices.Values(list)); err == nil {
		t.Fatal("ignored listing failure")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := countObjects(ctx, slices.Values(list[:0])); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
}
