//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestCapabilityAvailability(t *testing.T) {
	pool := isolatedAdminPool(t)
	srv := newWorkerAdminServer(pool)
	user := newWorkerAdminServer(pool)
	user.operators = nil
	ctx := t.Context()
	get := func(s *Server, path string, auth bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if auth {
			r = authed(r)
		}
		w := httptest.NewRecorder()
		s.Routes().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: got %d, want %d", path, w.Code, want)
		}
		return w
	}
	const path = "/v1/capabilities"
	get(srv, path, true, 404)
	for _, s := range []*Server{srv, user} {
		s.SetCapabilityCatalog(workerproto.NewRepo(pool))
		if get(s, "/v1/formats", true, 200).Header().Get("X-Octoconv-Capabilities") != "v1" {
			t.Fatal("missing discovery flag")
		}
		get(s, path, false, 401)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	owner, capability := insertListedWorker(t, pool)
	other, otherCapability := insertListedWorker(t, pool)
	exec(`INSERT INTO worker_capability_formats(capability_id,capability_version,source_format,target_format,client_operation) VALUES ($1,1,'jpg','png','convert'),($2,1,'png','jpg','convert')`, capability, otherCapability)
	insertListedSession(t, pool, other, "5 minutes", "1 second")
	check := func(s *Server, want string) {
		t.Helper()
		rec := get(s, path, true, 200)
		if !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
			t.Fatal("cacheable directory")
		}
		if s == user {
			for _, secret := range []string{capability, owner.String(), other.String(), "worker_id", "capability_id", "session_id"} {
				if strings.Contains(rec.Body.String(), secret) {
					t.Fatal("exposed operator metadata")
				}
			}
		}
		var body struct {
			Formats []formatCapability `json:"formats"`
			Accept  bool               `json:"accept_jobs"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !body.Accept {
			t.Fatal("invalid directory")
		}
		found := 0
		for _, row := range body.Formats {
			if row.Operation != "convert" {
				continue
			}
			switch {
			case row.Source == "jpg" && row.Target == "png":
				if row.State != want || s == srv && (row.WorkerID != owner.String() || row.CapabilityID != capability) {
					t.Fatalf("wrong owner or state %+v, want %s", row, want)
				}
				found++
			case row.Source == "png" && row.Target == "jpg":
				if row.State != "ready" || s == srv && row.WorkerID != other.String() {
					t.Fatal("engine siblings must be independent")
				}
				found++
			case row.Source == "png" && row.Target == "webp":
				if row.State != "unavailable" || row.WorkerID != "" {
					t.Fatal("unassigned pair")
				}
				found++
			}
		}
		if found != 3 {
			t.Fatalf("got %d expected pairs", found)
		}
	}
	check(srv, "unavailable")
	insertListedSession(t, pool, owner, "5 minutes", "2 minutes")
	check(srv, "unavailable")
	session := insertListedSession(t, pool, owner, "1 minute", "0 seconds")
	check(srv, "ready")
	check(user, "ready")
	exec(`UPDATE worker_identities SET operator_paused=true WHERE worker_id=$1`, owner)
	check(srv, "paused")
	check(user, "paused")
	exec(`UPDATE worker_identities SET operator_paused=false WHERE worker_id=$1`, owner)
	exec(`UPDATE worker_sessions SET drain_at=now() WHERE id=$1`, session.sessionID)
	check(srv, "unavailable")
	exec(`UPDATE worker_sessions SET drain_at=NULL,expires_at=now() WHERE id=$1`, session.sessionID)
	check(srv, "unavailable")
	exec(`UPDATE worker_sessions SET expires_at=now()+interval '1 hour',cert_expires_at=now() WHERE id=$1`, session.sessionID)
	check(srv, "unavailable")
	exec(`UPDATE worker_identities SET revoked_at=now() WHERE worker_id=$1`, other)
	var revoked struct {
		Formats []formatCapability `json:"formats"`
	}
	if err := json.Unmarshal(get(srv, path, true, 200).Body.Bytes(), &revoked); err != nil {
		t.Fatal(err)
	}
	for _, row := range revoked.Formats {
		if row.WorkerID == other.String() && row.State != "unavailable" {
			t.Fatal("revoked role was still available")
		}
	}
	if strings.Contains(get(user, path, true, 200).Body.String(), otherCapability) {
		t.Fatal("revocation leak")
	}
}

func TestCapabilityCatalogMatchesPreviewAndImagePDF(t *testing.T) {
	pool := isolatedAdminPool(t)
	server := newWorkerAdminServer(pool)
	server.SetCapabilityCatalog(workerproto.NewRepo(pool))
	server.operators = nil
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	preview, _ := insertListedWorker(t, pool)
	pdf, _ := insertListedWorker(t, pool)
	exec(`UPDATE worker_capabilities SET id='octoconv.render.image',client_operation='render',legacy_operation='render'
    WHERE worker_id=$1`, preview)
	exec(`UPDATE worker_capabilities SET id='octoconv.convert.imagepdf',legacy_engine=NULL,legacy_operation=NULL
    WHERE worker_id=$1`, pdf)
	exec(`INSERT INTO worker_capability_formats(capability_id,capability_version,source_format,target_format,client_operation)
   VALUES('octoconv.render.image',1,'jpg','png','render'),('octoconv.convert.imagepdf',1,'png','pdf','convert')`)
	insertListedSession(t, pool, preview, "10 seconds", "1 second")
	insertListedSession(t, pool, pdf, "10 seconds", "1 second")
	check := func(renderState, pdfState string) {
		t.Helper()
		w := httptest.NewRecorder()
		server.Routes().ServeHTTP(w, authed(httptest.NewRequest("GET", "/v1/capabilities", nil)))
		var body struct {
			Formats []formatCapability `json:"formats"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 {
			t.Fatalf("catalog: %d %v", w.Code, err)
		}
		var render, native string
		for _, f := range body.Formats {
			if f.Operation == "render" && f.Source == "jpg" && f.Target == "png" {
				render = f.State
			}
			if f.Operation == "convert" && f.Source == "png" && f.Target == "pdf" {
				native = f.State
			}
		}
		if render != renderState || native != pdfState {
			t.Fatalf("render=%q, pdf=%q", render, native)
		}
	}
	server.imagePDFAdmission = false
	check("unavailable", "")
	server.imagePDFAdmission = true
	check("unavailable", "unavailable")
	exec(`UPDATE worker_sessions SET manifest_sha256=repeat('a',64) WHERE worker_id=$1`, pdf)
	check("unavailable", "unavailable")
	exec(`UPDATE worker_sessions s SET manifest_sha256=i.manifest_sha256
      FROM worker_identities i WHERE s.worker_id=i.worker_id`)
	check("ready", "ready")
	exec(`UPDATE worker_identities SET operator_paused=true WHERE worker_id=$1`, preview)
	check("paused", "ready")
}
