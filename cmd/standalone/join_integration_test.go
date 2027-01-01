//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tileforge/octoconv/internal/db"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func listenTLS(t *testing.T, root, role string, config *tls.Config, handler http.Handler) string {
	t.Helper()
	dir := filepath.Join(root, role, "current")
	leaf, err := tls.LoadX509KeyPair(filepath.Join(dir, "public.crt"), filepath.Join(dir, "private.key"))
	if err != nil {
		t.Fatal(err)
	}
	config.Certificates = []tls.Certificate{leaf}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", config)
	if err != nil {
		t.Fatal(err)
	}
	server := http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	return ln.Addr().String()
}

// Requires a disposable PostgreSQL database, with no other tests using the
// same CAD capability. The only substitution is DNS and TCP port mapping.
func TestRemoteJoinThroughCore(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("set DATABASE_URL to a disposable database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, _, _ := testIssuer(t)
	pool, err := db.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err = db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repo := workerproto.NewRepo(pool)
	role := s.config.allowed["cad-render"]
	id, manifest, err := approvedFiles(filepath.Join(s.root, "core"), role)
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.ApproveInitial(ctx, id, manifest); err != nil {
		t.Fatal(err)
	}

	server, err := workerproto.ServerTLSConfig(repo)
	if err != nil {
		t.Fatal(err)
	}
	if !server.ClientCAs.AppendCertsFromPEM(read(t, s.root, "core", "ca.crt")) {
		t.Fatal("test CA")
	}
	handler := workerproto.NewHandler(repo, nil, nil, 0)
	socket := filepath.Join(t.TempDir(), "s")
	// macOS limits the length of Unix socket paths.
	if len(socket) > 100 {
		short, e := os.MkdirTemp("/tmp", "enroll-")
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = os.RemoveAll(short) })
		socket = filepath.Join(short, "s")
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	renewLn, err := net.Listen("unix", socket+"r")
	if err != nil {
		t.Fatal(err)
	}
	renewSrv := http.Server{ReadHeaderTimeout: time.Second, Handler: s.renewalHandler()}
	go func() { _ = renewSrv.Serve(renewLn) }()
	t.Cleanup(func() { _ = renewSrv.Close() })
	handler.SetRenewalSocket(socket + "r")
	core := listenTLS(t, s.root, "core", server, handler.Routes())
	signer := http.Server{ReadHeaderTimeout: time.Second, Handler: enrollmentHandler(func(_ context.Context, r signingRequest) (signedWorker, error) { return s.redeem(r, time.Now()) })}
	go func() { _ = signer.Serve(ln) }()
	t.Cleanup(func() { _ = signer.Close() })
	gateway := listenTLS(t, s.root, "enroll", &tls.Config{MinVersion: tls.VersionTLS13}, enrollmentHandler(relay(socket)))
	dial := func(ctx context.Context, network, target string) (net.Conn, error) {
		endpoint := map[string]string{testHost + ":8443": core, testHost + ":8444": gateway}[target]
		if endpoint == "" {
			return nil, errors.New("unexpected destination")
		}
		return (&net.Dialer{}).DialContext(ctx, network, endpoint)
	}
	enroll := func(name string) (invitation, string) {
		t.Helper()
		token, err := s.mint("cad-render", time.Minute, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(t.TempDir(), name)
		serial, err := join(ctx, token, token.Core, fingerprint(token.CA), dest, dial)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(read(t, dest, "public.crt"), read(t, s.grants, serial+".crt")) {
			t.Fatal("wrong certificate")
		}
		return token, dest
	}
	a, first := enroll("one")
	b, second := enroll("two")
	if a.ID != id || b.ID != id || bytes.Equal(read(t, first, "private.key"), read(t, second, "private.key")) {
		t.Fatal("replica identity or key reuse")
	}
	if !strings.Contains(string(read(t, first, "worker.env")), "CAD_STACK=model\n") || !bytes.Equal(read(t, first, "manifest.json"), manifest) {
		t.Fatal("wrong CAD configuration")
	}
	if _, err = join(ctx, a, a.Core, fingerprint(a.CA), first+"-replay", dial); !errors.Is(err, errDenied) {
		t.Fatalf("replay: %v", err)
	}
	if _, err = os.Stat(first + "-replay"); !os.IsNotExist(err) {
		t.Fatal("partial files after replay")
	}
	var sessions int
	if err = pool.QueryRow(ctx, "SELECT count(*) FROM worker_sessions WHERE worker_id=$1 AND closed_at IS NULL", id).Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("probe sessions left open: %d %v", sessions, err)
	}
	check := func(dir string) error {
		pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "public.crt"), filepath.Join(dir, "private.key"))
		if err != nil {
			return err
		}
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(read(t, dir, "ca.crt"))
		tr := &http.Transport{DialContext: dial, TLSClientConfig: &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13}}
		defer tr.CloseIdleConnections()
		return checkSession(ctx, tr, a, manifest)
	}

	if err = renewIdentity(ctx, first, func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("fresh certificate attempted renewal")
		return nil, errors.New("unreachable")
	}); err != nil {
		t.Fatal(err)
	}
	// Issue a real near-expiry leaf without changing the clock, listener or policy.
	old := shortLived(t, s, first)
	previous := t.TempDir()
	for _, name := range []string{"ca.crt", "public.crt", "private.key"} {
		if err = write(filepath.Join(previous, name), read(t, first, name), 0400, -1); err != nil {
			t.Fatal(err)
		}
	}
	if err = repo.SetDispatch(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if err = renewIdentity(ctx, first, dial); !errors.Is(err, workerproto.ErrRenewalDenied) {
		t.Fatalf("disabled worker: %v", err)
	}
	if err = repo.SetDispatch(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	// Pausing dispatch during maintenance must still allow the remote
	// replicas to rotate their certificates and open new sessions.
	admin := func(args ...string) []byte {
		t.Helper()
		cmd, err := parseAdmin(args)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err = cmd.run(ctx, repo, filepath.Join(s.root, "core"), &out); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	status := func(want string) {
		t.Helper()
		var report workerReport
		if err := json.Unmarshal(admin("status", id.String(), "--json"), &report); err != nil {
			t.Fatal(err)
		}
		if report.WorkerID != id.String() || report.Role != role.role || report.DispatchState != want {
			t.Fatalf("want %s, got %+v", want, report)
		}
	}
	admin("disable", role.role)
	status("disabled")
	if err = renewIdentity(ctx, first, func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("offline")
	}); err == nil {
		t.Fatal("renewed while offline")
	}
	if !bytes.Equal(read(t, first, "private.key"), read(t, previous, "private.key")) || check(first) != nil {
		t.Fatal("failed renewal changed active credentials")
	}

	// Simulate losing a committed response. A new key cannot obtain a second
	// certificate. Retrying with the persisted key must reproduce the first.
	gen := filepath.Join(first, "renew-"+old.leaf.SerialNumber.String())
	key, _, err := pendingKey(gen)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{DialContext: dial, TLSClientConfig: &tls.Config{RootCAs: old.roots, Certificates: []tls.Certificate{old.pair}, MinVersion: tls.VersionTLS13}}
	defer tr.CloseIdleConnections()
	request := makeRenewal(t, old, key)
	issued, err := workerproto.ExchangeRenewal(ctx, tr, a.Core, request)
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := privateKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = workerproto.ExchangeRenewal(ctx, tr, a.Core, makeRenewal(t, old, other)); !errors.Is(err, workerproto.ErrRenewalDenied) {
		t.Fatalf("second successor: %v", err)
	}
	if err = renewIdentity(ctx, first, dial); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(issued, read(t, first, "public.crt")) || bytes.Equal(read(t, first, "private.key"), read(t, previous, "private.key")) {
		t.Fatal("incorrect retry or key reuse")
	}
	if err = check(previous); err != nil {
		t.Fatalf("old leaf retired before HELLO: %v", err)
	}
	if err = check(first); err != nil {
		t.Fatalf("replacement HELLO: %v", err)
	}
	status("disabled")
	admin("enable", id.String())
	status("enabled")
	if check(previous) == nil {
		t.Fatal("retired leaf admitted")
	}
	if _, err = workerproto.ExchangeRenewal(ctx, tr, a.Core, request); err == nil {
		t.Fatal("renewed a retired leaf on existing connection")
	}
	serialID, leaf, err := revocationTarget(read(t, previous, "public.crt"), read(t, previous, "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.DenylistSerial(ctx, serialID, leaf.SerialNumber, fingerprint(leaf.RawIssuer)); err != nil {
		t.Fatal(err)
	}
	if check(first) == nil {
		t.Fatal("revoked leaf admitted")
	}
	if err = check(second); err != nil {
		t.Fatalf("other replica: %v", err)
	}
	// Explicit revocation must also close the overlap window before the
	// new worker has ever established its first session.
	_, pending := enroll("pending")
	original := shortLived(t, s, pending)
	if err = renewIdentity(ctx, pending, dial); err != nil {
		t.Fatal(err)
	}
	if err = repo.DenylistSerial(ctx, id, original.leaf.SerialNumber, fingerprint(original.leaf.RawIssuer)); err != nil {
		t.Fatal(err)
	}
	if check(pending) == nil {
		t.Fatal("pending replacement admitted after replica revocation")
	}
	if err = check(second); err != nil {
		t.Fatalf("unrelated replica denied: %v", err)
	}
	admin("revoke", role.role, "--confirm")
	status("revoked")
	if check(second) == nil {
		t.Fatal("revoked worker admitted")
	}
}
