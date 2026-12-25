//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/jobs"
)

const browserOrigin = "https://workspace.example"
const testPassword = "test-only password 12345"

type loginFixture struct {
	cookie        *http.Cookie
	authorization string
}

func TestWorkspaceAccounts(t *testing.T) {
	pool := isolatedAdminPool(t)
	ctx := t.Context()
	repo := clients.NewRepo(pool)
	salt := []byte("test")
	create := func(name string) uuid.UUID {
		id, err := repo.Create(ctx, name, auth.HashKey(salt, name))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	op := create("operator-key")
	customer := create("tenant-key")
	other := create("other-key")
	operators := map[uuid.UUID]struct{}{op: {}}
	if err := repo.ProtectOperators(ctx, operators); err != nil {
		t.Fatal(err)
	}
	srv, _ := newTestServer(jobs.NewRepo(pool), &fakeStorage{}, &fakeQueue{})
	srv.operators = operators
	srv.resolver = auth.NewResolver(repo, salt)
	srv.SetClientAdmin(repo, salt)
	authStore := accounts.New(pool, operators)
	srv.ssePollInterval = 25 * time.Millisecond
	router := srv.Routes()
	call := func(user loginFixture, method, path, body, origin string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if user.cookie != nil {
			req.AddCookie(user.cookie)
		}
		if user.authorization != "" {
			req.Header.Set("Authorization", user.authorization)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Octoconv-Workspace", "v1")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d, want %d", method, path, rec.Code, want)
		}
		if strings.Contains(rec.Body.String(), testPassword) || strings.Contains(rec.Body.String(), "password_hash") {
			t.Fatal("password in response")
		}
		return rec
	}
	api := loginFixture{authorization: "ApiKey operator-key"}
	anon := loginFixture{}
	const path = "/v1/system/users"
	const loginPath = "/v1/auth/login"
	call(anon, "POST", loginPath, "{}", browserOrigin, 404)
	for _, bad := range []string{"http://remote.test", "https://example.org/path", "https://user@host", "not-an-origin"} {
		if srv.SetWorkspace(authStore, bad) == nil {
			t.Fatal("invalid origin accepted")
		}
	}
	if err := srv.SetWorkspace(authStore, browserOrigin); err != nil {
		t.Fatal(err)
	}
	router = srv.Routes()
	call(loginFixture{authorization: "ApiKey tenant-key"}, "GET", path, "", "", 404)
	call(api, "GET", path, "", "", 200)
	add := func(client uuid.UUID, name, role string, code int) {
		t.Helper()
		body := fmt.Sprintf(`{"login":%q,"client_id":%q,"password":%q,"role":%q}`, name, client, testPassword, role)
		call(api, "POST", path, body, "", code)
	}
	add(op, "admin", "admin", 204)
	add(op, "dispatch", "operator", 204)
	add(op, "limited", "member", 204)
	add(customer, "customer", "member", 204)
	add(other, "reader", "viewer", 204)
	add(customer, "super", "admin", 422)
	add(customer, "CUSTOMER", "viewer", 409)
	add(customer, "test", "bad", 422)
	credentials := func(name, password string) string { return fmt.Sprintf(`{"login":%q,"password":%q}`, name, password) }
	login := func(name, password string) loginFixture {
		t.Helper()
		rec := call(anon, "POST", loginPath, credentials(name, password), browserOrigin, 200)
		var s accounts.Session
		if json.Unmarshal(rec.Body.Bytes(), &s) != nil || s.SessionID == uuid.Nil || s.ID == uuid.Nil {
			t.Fatal("session metadata")
		}
		cookies := rec.Result().Cookies()
		if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != "/" || cookies[0].Domain != "" || strings.Contains(rec.Body.String(), cookies[0].Value) {
			t.Fatal("unsafe cookie")
		}
		return loginFixture{cookie: cookies[0], authorization: "Session " + s.SessionID.String()}
	}
	call(anon, "POST", loginPath, credentials("admin", testPassword), "https://other.example", 401)
	call(anon, "POST", loginPath, credentials("admin", "wrong"), browserOrigin, 401)
	call(anon, "POST", loginPath, credentials("unknown", testPassword), browserOrigin, 401)
	admin := login("admin", testPassword)
	operator := login("dispatch", testPassword)
	limited := login("limited", testPassword)
	member := login("customer", testPassword)
	viewer := login("reader", testPassword)
	const session = "/v1/auth/session"
	const formats = "/v1/formats"
	call(loginFixture{cookie: admin.cookie}, "GET", formats, "", "", 401)
	call(loginFixture{authorization: admin.authorization, cookie: viewer.cookie}, "GET", formats, "", "", 401)
	call(loginFixture{authorization: admin.authorization}, "GET", formats, "", "", 401)
	call(admin, "GET", session, "", "", 200)
	call(admin, "GET", path, "", "", 200)
	call(operator, "GET", path, "", "", 404)
	call(operator, "GET", "/v1/system/clients", "", "", 404)
	call(operator, "POST", "/v1/system/workers/"+uuid.NewString()+"/invitations", "{}", browserOrigin, 404)
	call(operator, "GET", "/v1/system/queue", "", "", 200)
	call(operator, "GET", "/v1/system/audit", "", "", 404)
	call(limited, "GET", "/v1/system/clients", "", "", 404)
	call(limited, "GET", "/v1/system/queue", "", "", 404)
	call(member, "GET", "/v1/system/clients", "", "", 404)
	call(viewer, "GET", "/v1/jobs", "", "", 200)
	call(viewer, "POST", "/v1/jobs", "", browserOrigin, 404)
	call(viewer, "POST", "/v1/presets", "{}", browserOrigin, 404)
	call(viewer, "POST", "/v1/jobs/"+uuid.NewString()+"/cancel", "", browserOrigin, 404)
	call(member, "POST", "/v1/jobs", "", "https://bad.example", 401)
	call(member, "POST", "/v1/presets", "{}", "", 401)
	call(member, "POST", "/v1/presets", "{}", browserOrigin, 400)
	if h := call(operator, "GET", formats, "", "", 200).Header(); h.Get("X-Octoconv-Queue") != "v1" || h.Get("X-Octoconv-Users") != "" || h.Get("X-Octoconv-Clients") != "" {
		t.Fatal("operator permissions")
	}
	if h := call(admin, "GET", formats, "", "", 200).Header(); h.Get("X-Octoconv-Users") != "v1" || h.Get("X-Octoconv-Clients") != "v1" {
		t.Fatal("admin permissions")
	}
	if h := call(limited, "GET", formats, "", "", 200).Header(); h.Get("X-Octoconv-Queue") != "" || h.Get("X-Octoconv-Users") != "" {
		t.Fatal("inherited client permissions")
	}
	var job uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO jobs(operation,engine,status,client_id)VALUES('convert','image','queued',$1) RETURNING id`, customer).Scan(&job); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(call(member, "GET", "/v1/jobs", "", "", 200).Body.String(), job.String()) {
		t.Fatal("own client job missing")
	}
	if strings.Contains(call(viewer, "GET", "/v1/jobs", "", "", 200).Body.String(), job.String()) {
		t.Fatal("cross-client list")
	}
	call(viewer, "GET", "/v1/jobs/"+job.String(), "", "", 404)

	find := func(name string) accounts.User {
		t.Helper()
		var d struct {
			Users []accounts.User `json:"users"`
		}
		if err := json.Unmarshal(call(api, "GET", path, "", "", 200).Body.Bytes(), &d); err != nil {
			t.Fatal(err)
		}
		for _, u := range d.Users {
			if u.Login == name {
				return u
			}
		}
		t.Fatal("missing account")
		return accounts.User{}
	}
	access := func(actor loginFixture, u accounts.User, role string, enabled bool, status int) {
		t.Helper()
		call(actor, "PUT", path+"/"+u.ID.String()+"/access", fmt.Sprintf(`{"revision":%q,"role":%q,"enabled":%t}`, u.Revision, role, enabled), browserOrigin, status)
	}
	access(admin, find("admin"), "viewer", false, 409)
	u := find("customer")
	access(admin, u, "admin", true, 422)
	// Keep a real event stream open across the administrative change.
	stream := httptest.NewServer(router)
	defer stream.Close()
	request, err := http.NewRequestWithContext(ctx, "GET", stream.URL+"/v1/jobs/"+job.String()+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(member.cookie)
	request.Header.Set("Authorization", member.authorization)
	streaming := stream.Client()
	streaming.Timeout = 5 * time.Second
	response, err := streaming.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("SSE status %d", response.StatusCode)
	}
	access(admin, u, "viewer", true, 204)
	frames, err := io.ReadAll(response.Body)
	if err != nil || !strings.Contains(string(frames), "progress") {
		t.Fatalf("SSE did not close on revocation: %v", err)
	}
	access(admin, u, "member", true, 409)
	call(member, "GET", session, "", "", 401)
	member = login("customer", testPassword)
	call(member, "POST", "/v1/jobs", "", browserOrigin, 404)
	access(admin, find("customer"), "viewer", false, 204)
	call(anon, "POST", loginPath, credentials("customer", testPassword), browserOrigin, 401)
	access(admin, find("customer"), "member", true, 204)
	call(member, "GET", session, "", "", 401)

	u = find("reader")
	const next = "a different test password"
	call(admin, "POST", path+"/"+u.ID.String()+"/password", fmt.Sprintf(`{"revision":%q,"password":%q}`, u.Revision, next), browserOrigin, 204)
	call(viewer, "GET", session, "", "", 401)
	viewer = login("reader", next)
	call(viewer, "POST", "/v1/auth/password", fmt.Sprintf(`{"current_password":%q,"password":%q}`, next, testPassword), browserOrigin, 204)
	call(viewer, "GET", session, "", "", 401)
	viewer = login("reader", testPassword)
	if err := repo.SetEnabled(ctx, other, false); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetEnabled(ctx, other, true); err != nil {
		t.Fatal(err)
	}
	call(viewer, "GET", session, "", "", 401)
	call(admin, "POST", "/v1/auth/logout", "", browserOrigin, 204)
	call(admin, "GET", session, "", "", 401)
	call(api, "GET", formats, "", "", 200)
}

func TestWorkspaceSessionBoundaries(t *testing.T) {
	pool := isolatedAdminPool(t)
	ctx := t.Context()
	repo := clients.NewRepo(pool)
	client, err := repo.Create(ctx, "team", auth.HashKey([]byte("test"), "team"))
	if err != nil {
		t.Fatal(err)
	}
	other, err := repo.Create(ctx, "restricted", auth.HashKey([]byte("test"), "restricted"))
	if err != nil {
		t.Fatal(err)
	}
	ops := map[uuid.UUID]struct{}{client: {}, other: {}}
	if err = repo.ProtectOperators(ctx, ops); err != nil {
		t.Fatal(err)
	}
	service := accounts.New(pool, ops)
	actor := accounts.Actor{ClientID: client}
	if err = service.Create(ctx, actor, other, "cross", "viewer", testPassword); err != accounts.ErrMissing {
		t.Fatal("another protected client was writable")
	}
	if err = service.Create(ctx, actor, client, "admin", "admin", testPassword); err != nil {
		t.Fatal(err)
	}
	if err = service.Create(ctx, actor, client, "bad", "member", "short"); err != accounts.ErrInvalid {
		t.Fatal("short password accepted")
	}
	login := func(old string) (accounts.Session, string) {
		t.Helper()
		s, k, err := service.Login(ctx, "ADMIN", testPassword, old)
		if err != nil {
			t.Fatal(err)
		}
		return s, k
	}
	first, k := login("")
	second, k2 := login(k)
	if _, err := service.Resolve(ctx, first.SessionID, k); err != accounts.ErrDenied {
		t.Fatal("previous cookie still valid")
	}
	if _, err := accounts.New(pool, nil).Resolve(ctx, second.SessionID, k2); err != accounts.ErrDenied {
		t.Fatal("operator permission survived grant removal")
	}
	if _, err := pool.Exec(ctx, `UPDATE workspace_sessions SET expires_at=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Resolve(ctx, second.SessionID, k2); err != accounts.ErrDenied {
		t.Fatal("expired session accepted")
	}
	oldest, oldKey := login("")
	for range 8 {
		login("")
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workspace_sessions WHERE user_id=$1`, first.ID).Scan(&n); err != nil || n != 8 {
		t.Fatalf("session bound: %d %v", n, err)
	}
	if _, err := service.Resolve(ctx, oldest.SessionID, oldKey); err != accounts.ErrDenied {
		t.Fatal("oldest session not pruned")
	}
}

func TestWorkspaceRechecksAuthorityAndRecovery(t *testing.T) {
	ctx := t.Context()
	pool := isolatedAdminPool(t)
	repo := clients.NewRepo(pool)
	op, err := repo.Create(ctx, "operators", auth.HashKey([]byte("test"), "op"))
	if err != nil {
		t.Fatal(err)
	}
	client, err := repo.Create(ctx, "client", auth.HashKey([]byte("test"), "team"))
	if err != nil {
		t.Fatal(err)
	}
	ops := map[uuid.UUID]struct{}{op: {}}
	if err = repo.ProtectOperators(ctx, ops); err != nil {
		t.Fatal(err)
	}
	store := accounts.New(pool, ops)
	key := accounts.Actor{ClientID: op}
	if err = store.Create(ctx, key, op, "alice", accounts.Admin, testPassword); err != nil {
		t.Fatal(err)
	}
	if err = store.Create(ctx, key, client, "member", accounts.Member, testPassword); err != nil {
		t.Fatal(err)
	}
	admin, _, err := store.Login(ctx, "alice", testPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	member, token, err := store.Login(ctx, "member", testPassword, "")
	if err != nil {
		t.Fatal(err)
	}

	// A principal captured at request start may be obsolete by the time its
	// JSON body has been decoded. All management writes must reauthorize.
	stale := accounts.Actor{ClientID: op, UserID: admin.ID, SessionID: admin.SessionID}
	if err = store.Access(ctx, key, admin.ID, admin.Revision, accounts.Member, true); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		store.Create(ctx, stale, client, "pending", accounts.Viewer, testPassword),
		store.Access(ctx, stale, member.ID, member.Revision, accounts.Viewer, true),
		store.Reset(ctx, stale, member.ID, member.Revision, "another long password"),
	} {
		if err != accounts.ErrDenied {
			t.Fatalf("stale administrator allowed: %v", err)
		}
	}
	if _, err = store.Resolve(ctx, member.SessionID, token); err != nil {
		t.Fatal("denied change revoked target")
	}
	marker := uuid.NewString()
	if err = accounts.Recover(ctx, pool, marker); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Resolve(ctx, member.SessionID, token); err != accounts.ErrDenied {
		t.Fatal("restored session accepted")
	}
	readMember := func() accounts.User {
		users, err := store.List(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range users {
			if u.ID == member.ID {
				return u
			}
		}
		t.Fatal("missing restored user")
		return accounts.User{}
	}
	u := readMember()
	if u.Enabled {
		t.Fatal("restored user enabled")
	}
	if err = store.Access(ctx, key, u.ID, u.Revision, accounts.Member, true); err != accounts.ErrConflict {
		t.Fatal("enabled without reset")
	}
	const replacement = "new password after recovery"
	if err = store.Reset(ctx, key, u.ID, u.Revision, replacement); err != nil {
		t.Fatal(err)
	}
	if err = store.Access(ctx, key, u.ID, readMember().Revision, accounts.Member, true); err != nil {
		t.Fatal(err)
	}
	if err = accounts.Recover(ctx, pool, marker); err != nil {
		t.Fatal(err)
	}
	if _, _, err = store.Login(ctx, u.Login, testPassword, ""); err != accounts.ErrDenied {
		t.Fatal("old password accepted after restore")
	}
	if _, _, err = store.Login(ctx, u.Login, replacement, ""); err != nil {
		t.Fatal("normal restart reset replacement password")
	}
}

func TestWorkspaceRepeatableReadSuspension(t *testing.T) {
	ctx := t.Context()
	pool := isolatedAdminPool(t)
	repo := clients.NewRepo(pool)
	client, err := repo.Create(ctx, "tenant", auth.HashKey([]byte("salt"), "key"))
	if err != nil {
		t.Fatal(err)
	}
	operator, err := repo.Create(ctx, "ops", auth.HashKey([]byte("salt"), "operator"))
	if err != nil {
		t.Fatal(err)
	}
	store := accounts.New(pool, map[uuid.UUID]struct{}{operator: {}})
	if err = store.Create(ctx, accounts.Actor{ClientID: operator}, client, "user", accounts.Viewer, testPassword); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT id FROM clients WHERE id=$1`, client); err != nil {
		t.Fatal(err)
	}
	// A session committed after this snapshot can be invisible to the trigger.
	session, token, err := store.Login(ctx, "user", testPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `UPDATE clients SET disabled_at=now() WHERE id=$1`, client); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = repo.SetEnabled(ctx, client, true); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Resolve(ctx, session.SessionID, token); err != accounts.ErrDenied {
		t.Fatal("suspended session came back")
	}
}

// Hold the same client lock as Login until suspension is queued. The
// suspension trigger must delete even the session committed during its wait.
func TestWorkspaceSuspensionWaitsForLogin(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	pool := isolatedAdminPool(t)
	repo := clients.NewRepo(pool)
	client, err := repo.Create(ctx, "team", auth.HashKey([]byte("salt"), "user"))
	if err != nil {
		t.Fatal(err)
	}
	operator, err := repo.Create(ctx, "ops", auth.HashKey([]byte("salt"), "ops"))
	if err != nil {
		t.Fatal(err)
	}
	service := accounts.New(pool, map[uuid.UUID]struct{}{operator: {}})
	if err = service.Create(ctx, accounts.Actor{ClientID: operator}, client, "member", accounts.Member, testPassword); err != nil {
		t.Fatal(err)
	}

	cfg := pool.Config()
	cfg.MaxConns = 1
	cfg.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
	other, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var pid int
	if err = other.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT id FROM clients WHERE id=$1 FOR SHARE`, client); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- clients.NewRepo(other).SetEnabled(ctx, client, false) }()
	for {
		var waiting bool
		if err = tx.QueryRow(ctx, "SELECT cardinality(pg_blocking_pids($1))>0", pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO workspace_sessions(user_id,token_hash,client_epoch,user_revision)
 SELECT id,$1,0,revision FROM workspace_users WHERE client_id=$2`, make([]byte, 32), client); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	var n int
	if err = pool.QueryRow(ctx, "SELECT count(*) FROM workspace_sessions").Scan(&n); err != nil || n != 0 {
		t.Fatalf("unremoved sessions %d: %v", n, err)
	}
}
