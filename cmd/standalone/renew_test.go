package main

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tileforge/octoconv/internal/workerproto"
)

func shortLived(t *testing.T, s issuer, dir string) remoteIdentity {
	t.Helper()
	current, err := readRemote(dir)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := loadCA(filepath.Join(s.root, "authority"), time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	template := *current.leaf
	template.NotAfter = time.Now().Add(24 * time.Hour)
	public, err := issue(&template, ca.cert, current.leaf.PublicKey.(*ecdsa.PublicKey), ca.key)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "public.crt"), filepath.Join(s.grants, template.SerialNumber.String()+".crt")} {
		if err = write(path, public, 0400, -1); err != nil {
			t.Fatal(err)
		}
	}
	due, err := readRemote(dir)
	if err != nil {
		t.Fatal(err)
	}
	return due
}

func makeRenewal(t *testing.T, old remoteIdentity, key *ecdsa.PrivateKey) workerproto.Renewal {
	t.Helper()
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	req := workerproto.Renewal{CSR: csr}
	req.Proof, err = ecdsa.SignASN1(rand.Reader, old.pair.PrivateKey.(*ecdsa.PrivateKey), req.Digest(old.leaf))
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestRenewalRequiresRemoteLeafAndFreshKey(t *testing.T) {
	s, _, _ := testIssuer(t)
	// A locally provisioned replica shares the remote role and UUID but
	// has no remote grant in the private issuer store.
	dir := filepath.Join(s.root, "archive", "current")
	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "public.crt"), filepath.Join(dir, "private.key"))
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	old := remoteIdentity{pair: pair, leaf: leaf}
	key, _, err := privateKey()
	if err != nil {
		t.Fatal(err)
	}
	req := makeRenewal(t, old, key)
	req.PeerDER = leaf.Raw
	due := leaf.NotAfter.Add(-renewBefore)
	for _, when := range []time.Time{due.Add(-time.Second), leaf.NotAfter} {
		if _, err = req.Validate(leaf, when); !errors.Is(err, workerproto.ErrRenewalDenied) {
			t.Fatalf("outside renewal window: %v", err)
		}
	}
	if _, err = req.Validate(leaf, due); err != nil {
		t.Fatal(err)
	}
	if _, err = s.renew(req, due); !errors.Is(err, errDenied) {
		t.Fatalf("local renewal: %v", err)
	}
	if _, err = makeRenewal(t, old, pair.PrivateKey.(*ecdsa.PrivateKey)).Validate(leaf, due); err == nil {
		t.Fatal("reused private key")
	}
	req.Proof[0] ^= 1
	if _, err = req.Validate(leaf, due); err == nil {
		t.Fatal("accepted modified proof")
	}
}

func TestPrivateGeneration(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "next")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if err := privateGeneration(link); err == nil {
		t.Fatal("followed generation symlink")
	}
}
