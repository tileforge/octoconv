//go:build integration

package workflow

import (
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/audit"
)

func TestAuditWorkflowPublication(t *testing.T) {
	pool := testPool(t)
	cap := insertCapability(t, pool, capabilitySpec{})
	actor := uuid.New()
	ctx := audit.Operator(t.Context(), actor, "operator")
	in := PublishInput{Name: uniqueName(), Version: 1, ClientIDs: []uuid.UUID{insertClient(t, pool)}, Steps: twoSteps(cap.id), Budgets: imageBudget()}
	if _, err := NewStore(pool).Publish(ctx, in); err != nil {
		t.Fatal(err)
	}
	page, err := audit.NewStore(pool).List(ctx, audit.Filter{Actor: &actor, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 || page.Events[0].Action != "workflow.published" || page.Events[0].Details.Steps != 2 ||
		page.Events[0].Details.Clients != 1 || page.Events[0].TargetName != in.Name {
		t.Fatalf("invalid publication record: %+v", page)
	}
}
