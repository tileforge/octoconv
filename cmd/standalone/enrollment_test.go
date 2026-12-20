package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testHost = "workers.octoconv.test"

func testIssuer(t *testing.T) (issuer, owners, []worker) {
	t.Helper()
	root, owner, now := installation(t)
	if err := os.Mkdir(filepath.Join(root, "enroll"), 0755); err != nil {
		t.Fatal(err)
	}
	cfg, workers, err := deployment(catalog[:1], testHost, "cad,archive,image")
	if err != nil {
		t.Fatal(err)
	}
	owner.remote = cfg
	if err = owner.provision(root, workers, now, true); err != nil {
		t.Fatal(err)
	}
	return issuer{cfg, root, t.TempDir()}, owner, workers
}

func makeRequest(t *testing.T, token invitation) signingRequest {
	t.Helper()
	key, _, err := privateKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	ticket := ed25519.NewKeyFromSeed(token.Seed)
	return signingRequest{token.Role, ticket.Public().(ed25519.PublicKey), csr, ed25519.Sign(ticket, csr)}
}

func TestRemoteDeployment(t *testing.T) {
	for _, host := range []string{"", "localhost", "127.0.0.1", "host.test:443", "example.test/path", "*.example.test", "user@host.test", "host.test\nKEY=x"} {
		if _, _, err := deployment(nil, host, "cad"); err == nil {
			t.Errorf("invalid host accepted %q", host)
		}
	}
	if _, _, err := deployment(nil, testHost, "unknown"); err == nil {
		t.Fatal("unknown role accepted")
	}
	s, owner, workers := testIssuer(t)
	if len(workers) != 3 || !s.config.only["cad-render"] || s.config.only["archive"] {
		t.Fatalf("bad selection %+v", s.config)
	}
	for _, name := range []string{"cad-render", "image"} {
		if entries, err := os.ReadDir(filepath.Join(s.root, name)); err != nil || len(entries) > 0 {
			t.Fatal("local credentials created for remote-only role")
		}
	}
	for _, name := range []string{"storage", "core", "enroll"} {
		host := testHost
		if name == "enroll" {
			host = "join." + host
		}
		verifyLeaf(t, s.root, name, time.Now(), x509.ExtKeyUsageServerAuth, host)
	}
	// Enabling a local instance later keeps the same approved identity.
	id := read(t, s.root, "core", "image.id")
	cfg, all, err := deployment(catalog[:2], testHost, "cad,image")
	if err != nil {
		t.Fatal(err)
	}
	owner.remote = cfg
	if err = owner.provision(s.root, all, time.Now(), true); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(id, read(t, s.root, "image", "worker.id")) {
		t.Fatal("identity changed")
	}
}

func TestGrantBoundaries(t *testing.T) {
	s, _, _ := testIssuer(t)
	now := time.Now()
	for _, bad := range []time.Duration{-time.Second, 0, time.Hour + 1} {
		if _, err := s.mint("image", bad, now); err == nil {
			t.Error("bad TTL accepted")
		}
	}
	if _, err := s.mint("probe", time.Minute, now); err == nil {
		t.Fatal("unapproved role")
	}
	token, err := s.mint("image", time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	req := makeRequest(t, token)
	if bytes.Contains(read(t, s.grants, filepath.Base(ticketFile(s.grants, req.Ticket))), token.Seed) {
		t.Fatal("issuer stored private ticket")
	}
	for _, name := range []string{"role", "proof", "substitution", "malformed CSR", "unknown ticket"} {
		t.Run(name, func(t *testing.T) {
			bad := req
			switch name {
			case "role":
				bad.Role = "cad-render"
			case "proof":
				bad.Proof = nil
			case "substitution":
				bad.CSR = makeRequest(t, token).CSR
			case "malformed CSR":
				bad.CSR = []byte("invalid")
				bad.Proof = ed25519.Sign(ed25519.NewKeyFromSeed(token.Seed), bad.CSR)
			case "unknown ticket":
				bad.Ticket = make(ed25519.PublicKey, ed25519.PublicKeySize)
			}
			if _, err := s.redeem(bad, now); !errors.Is(err, errDenied) {
				t.Fatalf("rejected request: %v", err)
			}
		})
	}
	if _, err := s.redeem(req, token.Expires); !errors.Is(err, errDenied) {
		t.Fatal("expired invitation accepted")
	}
	if err = s.expire(token.Expires); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(ticketFile(s.grants, req.Ticket)); !os.IsNotExist(err) {
		t.Fatal("expired record retained")
	}
}

func TestOneWinnerAcrossIssuers(t *testing.T) {
	s, _, _ := testIssuer(t)
	token, err := s.mint("cad-render", 10*time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req := makeRequest(t, token)
	var won atomic.Int32
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			result, err := s.redeem(req, time.Now())
			if errors.Is(err, errDenied) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			won.Add(1)
			ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: token.CA})
			id, leaf, err := revocationTarget(result.Certificate, ca)
			if err != nil || id != token.ID {
				t.Errorf("invalid leaf: %v", err)
				return
			}
			if !bytes.Equal(read(t, s.grants, leaf.SerialNumber.String()+".crt"), result.Certificate) {
				t.Error("missing audit certificate")
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("got %d accepted requests", won.Load())
	}
	if _, err = s.redeem(req, time.Now()); !errors.Is(err, errDenied) {
		t.Fatalf("replayed: %v", err)
	}
}

func TestEnrollmentBoundedInput(t *testing.T) {
	h := enrollmentHandler(func(context.Context, signingRequest) (signedWorker, error) {
		t.Fatal("unexpected signer call")
		return signedWorker{}, nil
	})
	for _, v := range [][]byte{[]byte("{}{}"), []byte(`{"admin":true}`), bytes.Repeat([]byte(" "), maxMessage+1)} {
		req := httptest.NewRequest(http.MethodPost, joinPath, bytes.NewReader(v))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != 400 {
			t.Fatalf("bad input status %d", res.Code)
		}
	}
}

func TestPrivateInvitationAndPin(t *testing.T) {
	s, _, _ := testIssuer(t)
	token, err := s.mint("image", time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(token)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "token")
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = readInvitation(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = readInvitation(path); err == nil {
		t.Fatal("read a public token file")
	}
	dir := t.TempDir()
	dial := func(context.Context, string, string) (net.Conn, error) {
		t.Error("dialed before checking token")
		return nil, errDenied
	}
	pin := fingerprint(token.CA)
	for _, tc := range []struct{ core, pin, out string }{
		{token.Core, "wrong", dir + "/new"}, {"http://" + testHost + ":8443", pin, dir + "/new"}, {"https://other.test:8443", pin, dir + "/new"}, {token.Core, pin, dir},
	} {
		if _, err := join(t.Context(), token, tc.core, tc.pin, tc.out, dial); err == nil {
			t.Error("accepted invalid join")
		}
	}
	if _, err = os.Stat(dir + "/new"); !os.IsNotExist(err) {
		t.Fatal("wrote unverified credentials")
	}
}
