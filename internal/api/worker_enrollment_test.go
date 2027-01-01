//go:build integration

package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/enrollment"
	"github.com/tileforge/octoconv/internal/workerproto"
)

type testEnrollment struct {
	id      uuid.UUID
	issue   int
	pending bool
}

func (f *testEnrollment) Exchange(_ context.Context, r enrollment.Request) (enrollment.Reply, error) {
	var response enrollment.Reply
	if r.ID != f.id {
		return response, enrollment.ErrDenied
	}
	expiry := time.Now().UTC().Add(time.Minute)
	ref := strings.Repeat("a", 64)
	root := strings.Repeat("b", 64)
	switch r.Action {
	case "issue":
		f.issue++
		f.pending = true
		response.Reference = ref
		response.Ticket = &enrollment.Invitation{ID: f.id, Role: "image", Core: "https://workers.example.test:8443", CA: []byte("ca"), Seed: make([]byte, 32), Expires: expiry}
	case "cancel":
		if r.Reference != ref || !f.pending {
			return response, enrollment.ErrDenied
		}
		f.pending = false
	case "list":
		response.Issuer = root
		response.Inventory = &enrollment.Inventory{ID: f.id, Role: "image", Allowed: true, Core: "https://workers.example.test:8443",
			Fingerprint: root, Pending: []enrollment.Pending{}, Certificates: []enrollment.Certificate{{Serial: "81237123123456789123", Expires: expiry}}}
	case "lookup":
		if r.Serial != "81237123123456789123" {
			return response, enrollment.ErrDenied
		}
		response.Issuer = root
	default:
		return response, enrollment.ErrDenied
	}
	return response, nil
}

func TestWorkerEnrollmentAPI(t *testing.T) {
	pool := workerAdminPool(t)
	id, _ := insertListedWorker(t, pool)
	repo := workerproto.NewRepo(pool)
	control := &testEnrollment{id: id}
	s := newWorkerAdminServer(pool)
	s.SetAuditLog(audit.NewStore(pool))
	path := "/v1/system/workers/" + id.String()
	a := adminFixture{Handler: s.Routes(), token: testClientKey}
	a.call(t, a.token, "GET", path+"/enrollment", "", 404)
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get("X-Octoconv-Enrollment") != "" {
		t.Fatal("disabled capability")
	}
	s.SetWorkerEnrollment(repo.EnrollmentAdmin(control))
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get("X-Octoconv-Enrollment") != "v1" {
		t.Fatal("missing discovery")
	}
	for _, body := range []string{`{}`, `{"ttl_seconds":60,"extra":1}`, `{"ttl_seconds":60,"ttl_seconds":60}`} {
		a.call(t, a.token, "POST", path+"/invitations", body, 400)
	}
	for _, body := range []string{`{"ttl_seconds":0}`, `{"ttl_seconds":3601}`} {
		a.call(t, a.token, "POST", path+"/invitations", body, 422)
	}
	issued := a.call(t, a.token, "POST", path+"/invitations", `{"ttl_seconds":60}`, 201)
	if !strings.Contains(issued.Header().Get("Cache-Control"), "no-store") || !strings.Contains(issued.Body.String(), "secret") || control.issue != 1 {
		t.Fatal("bad invitation response")
	}
	cancel := path + "/invitations/" + strings.Repeat("a", 64)
	a.call(t, a.token, "DELETE", cancel, "", 204)
	a.call(t, a.token, "DELETE", cancel, "", 404)
	a.call(t, a.token, "DELETE", path+"/certificates/1", "", 404)
	for range 2 {
		a.call(t, a.token, "DELETE", path+"/certificates/81237123123456789123", "", 204)
	}
	list := a.call(t, a.token, "GET", path+"/enrollment", "", 200)
	var v enrollment.Inventory
	if json.Unmarshal(list.Body.Bytes(), &v) != nil || len(v.Certificates) != 1 || !v.Certificates[0].Revoked || strings.Contains(list.Body.String(), "secret") {
		t.Fatal("bad certificate list")
	}
	events := a.events(t, "target_id="+id.String()).Events
	if len(events) != 3 || events[0].Action != "worker.certificate_revoked" || events[1].Action != "worker.invitation_canceled" || events[2].Details.TTLSeconds != 60 {
		t.Fatalf("bad journal: %+v", events)
	}
	if err := repo.RevokeWorker(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	a.call(t, a.token, "POST", path+"/invitations", `{"ttl_seconds":60}`, 404)
	if control.issue != 1 {
		t.Fatal("issued for revoked worker")
	}
	s.operators = map[uuid.UUID]struct{}{}
	for _, tc := range []struct{ method, path string }{{"POST", path + "/invitations"}, {"DELETE", cancel}, {"GET", path + "/enrollment"}, {"DELETE", path + "/certificates/1"}} {
		a.call(t, a.token, tc.method, tc.path, "", 404)
		a.call(t, "", tc.method, tc.path, "", 401)
	}
}
