//go:build integration

package presets

import (
	"testing"
)

func TestPDFPresetUpdateRetainsValidVersion(t *testing.T) {
	r := newTestRepo(t)
	client := createTestClient(t, r)
	name := uniqueName(t, "pdf")
	_, version, err := r.Create(t.Context(), CreateParams{Name: name, Scope: ScopeUser, ClientID: &client, Operation: "pdf",
		TargetFormat: "pdf", Options: map[string]any{"action": "merge"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Update(t.Context(), ScopeUser, &client, name, "pdf", nil, ""); err == nil {
		t.Fatal("empty replacement accepted")
	}
	active, err := r.Resolve(t.Context(), client, name)
	if err != nil || active.Version != version || active.Options["action"] != "merge" {
		t.Fatalf("lost valid version: %+v, %v", active, err)
	}
	if _, err = r.UpdateWithVersion(t.Context(), MutationParams{Scope: ScopeUser, ClientID: &client, Name: name,
		ExpectedVersion: &version, TargetFormat: "zip", Options: map[string]any{"action": "split"}}); err != nil {
		t.Fatal(err)
	}
}
