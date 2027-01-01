package workflow

import (
	"testing"
	"time"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestStoryboardWorkflowBudget(t *testing.T) {
	av := convert.EngineAV
	maximum := time.Duration(workerproto.FileLinkMaxTTLSeconds) * time.Second
	for _, tc := range []struct {
		budget time.Duration
		want   time.Duration
		ok     bool
	}{
		{0, 120 * time.Second, true},
		{753 * time.Second, 753 * time.Second, true},
		{maximum, maximum, true},
		{maximum + time.Second, 0, false},
		{time.Hour, 0, false},
	} {
		budgets := map[string]time.Duration{av: tc.budget}
		engine, ok := stepEngine(workerproto.StoryboardCapability, 1, &av, convert.OperationStoryboard, "mp4", "webp", budgets)
		if ok != tc.ok || ok && engine != av {
			t.Fatalf("budget %v: got %q, %t", tc.budget, engine, ok)
		}
		if ok {
			if got, found := stepBudget(workerproto.StoryboardCapability, engine, budgets); !found || got != tc.want {
				t.Errorf("budget %v: got %v, want %v", tc.budget, got, tc.want)
			}
		}
	}
}
