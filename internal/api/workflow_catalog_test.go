//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/workflow"
)

func TestWorkflowDiscovery(t *testing.T) {
	pool := isolatedAdminPool(t)
	server, admin := newWorkflowOperator(pool, jobs.NewRepo(pool), &fakeStorage{}, &fakeQueue{})
	capability := insertAPICapability(t, pool)
	user, client := newWorkflowOperator(pool, jobs.NewRepo(pool), &fakeStorage{}, &fakeQueue{})
	user.operators = nil
	insertAPIClient(t, pool, client)
	insertAPIClient(t, pool, admin)
	get := func(s *Server, path string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		s.Routes().ServeHTTP(w, authed(httptest.NewRequest(http.MethodGet, path, nil)))
		if w.Code != want {
			t.Fatalf("GET %s: got %d, want %d", path, w.Code, want)
		}
		return w
	}
	const catalog = "/v1/system/workflows/catalog"
	const flag = "X-Octoconv-Workflows"
	if get(server, "/v1/formats", 200).Header().Get(flag) != "manage" || get(user, "/v1/formats", 200).Header().Get(flag) != "run" {
		t.Fatal("role discovery")
	}
	get(user, catalog, 404)
	get(user, "/v1/system/workflows", 404)
	var options struct {
		Steps  []workflow.Option `json:"steps"`
		Client uuid.UUID         `json:"client_id"`
	}
	if err := json.Unmarshal(get(server, catalog, 200).Body.Bytes(), &options); err != nil || options.Client != admin || len(options.Steps) != 2 || options.Steps[0].Source != "jpg" || options.Steps[0].Capability != capability {
		t.Fatalf("unexpected options %+v: %v", options, err)
	}
	publish := func(version int, grants []uuid.UUID) {
		t.Helper()
		w := postSystemWorkflow(t, server, map[string]any{"name": "test", "version": version, "client_ids": grants, "steps": apiSteps(capability)})
		if w.Code != 201 {
			t.Fatalf("publish %d", w.Code)
		}
	}
	publish(1, []uuid.UUID{admin, client})
	publish(2, []uuid.UUID{admin})
	read := func() workflow.GrantedDefinition {
		t.Helper()
		w := get(user, "/v1/workflows", 200)
		for _, private := range []string{admin.String(), client.String(), capability, "client_ids", "parameters"} {
			if strings.Contains(w.Body.String(), private) {
				t.Fatal("leaked administrator data")
			}
		}
		var body struct {
			Items []workflow.GrantedDefinition `json:"workflows"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Items) != 1 || body.Items[0].Version != 1 {
			t.Fatal("incorrect version grants")
		}
		return body.Items[0]
	}
	if d := read(); !d.Available || d.BudgetSeconds != 2*options.Steps[0].BudgetSeconds || len(d.Steps) != 2 {
		t.Fatalf("unexpected grant: %+v", d)
	}
	run := postWorkflow(t, user, "test.jpeg", pngBytesFixture(), map[string]string{"workflow": "test@1", "deadline": time.Now().Add(24 * time.Hour).Format(time.RFC3339)})
	if run.Code != 201 {
		t.Fatalf("run %d", run.Code)
	}
	id := decodeCreatedJob(t, run)
	path := "/v1/jobs/" + id.String()
	if get(user, path, 200).Header().Get("X-Octoconv-Workflow") != "v1" || get(server, path, 404).Header().Get("X-Octoconv-Workflow") != "" {
		t.Fatal("incorrect job marker")
	}
	if r := get(user, path+"/workflow", 200); r.Header().Get("X-Octoconv-Workflow-Ref") != "test@1" {
		t.Fatal("missing version")
	}
	if _, err := pool.Exec(t.Context(), `UPDATE jobs SET status='failed',finished_at=now() WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	r := get(user, path+"/workflow", 200)
	if r.Header().Get("X-Octoconv-Workflow-Stopped-Step") == "" || !strings.Contains(r.Body.String(), `"current_step":null`) {
		t.Fatal("missing stopped step or changed status contract")
	}
	if get(server, path+"/workflow", 404).Header().Get("X-Octoconv-Workflow-Ref") != "" {
		t.Fatal("leaked workflow reference")
	}
	for _, change := range []string{
		`UPDATE worker_identities SET operator_paused=true`,
		`UPDATE worker_identities SET operator_paused=false,dispatch_enabled=false`,
		`UPDATE worker_identities SET dispatch_enabled=true,revoked_at=now()`,
		`UPDATE worker_identities SET revoked_at=NULL; UPDATE worker_capability_ports SET max_count=2`,
		`UPDATE worker_capability_ports SET max_count=1; UPDATE worker_capabilities SET parameter_schema='{"type":"object","required":["missing"]}'`,
	} {
		if _, err := pool.Exec(t.Context(), change); err != nil {
			t.Fatal(err)
		}
		if d := read(); d.Available || d.BudgetSeconds != 0 {
			t.Fatalf("invalid workflow available: %+v", d)
		}
		if err := json.Unmarshal(get(server, catalog, 200).Body.Bytes(), &options); err != nil || len(options.Steps) != 0 {
			t.Fatal("ineligible transition in catalog")
		}
	}
}
