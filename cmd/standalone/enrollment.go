package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/db"
	"github.com/tileforge/octoconv/internal/workerproto"
)

const (
	maxTTL     = time.Hour
	maxMessage = 16 << 10
	joinPath   = "/enroll/v1/workers"
	socketPath = "/join/socket/issuer.sock"
)

type remoteConfig struct {
	host    string
	allowed map[string]worker
	only    map[string]bool
}

func (i identity) names() []string {
	if i.external == "" {
		return []string{i.name}
	}
	return []string{i.name, i.external}
}

var dnsLabel = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

func validHost(s string) bool {
	if len(s) > 240 || !strings.Contains(s, ".") || net.ParseIP(s) != nil || strings.HasSuffix(s, ".localhost") {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func roleName(s string) string {
	if s == "cad" {
		return "cad-render"
	}
	return s
}

// The operator enables individual capabilities. A remote CAD renderer does not
// implicitly get the other three CAD roles or require a local CAD image.
func deployment(local []worker, host, roles string) (remoteConfig, []worker, error) {
	if host == "" && roles == "" {
		return remoteConfig{}, local, nil
	}
	if !validHost(host) {
		return remoteConfig{}, nil, errors.New("WORKER_PUBLIC_HOST must be a fully qualified lower-case DNS name")
	}
	cfg := remoteConfig{host: host, allowed: make(map[string]worker), only: make(map[string]bool)}
	for _, name := range strings.Split(roles, ",") {
		role := roleName(strings.TrimSpace(name))
		for _, w := range catalog {
			if w.role == role {
				cfg.allowed[role] = w
				cfg.only[role] = true
			}
		}
		if _, ok := cfg.allowed[role]; !ok {
			return remoteConfig{}, nil, errors.New("invalid REMOTE_WORKERS role")
		}
	}
	local = local[:len(local):len(local)] // Keep the caller’s backing array unchanged.
	for _, w := range local {
		delete(cfg.only, w.role)
	}
	for _, w := range catalog {
		if cfg.only[w.role] {
			local = append(local, w)
		}
	}
	return cfg, local, nil
}

func (cfg remoteConfig) origin() string { return "https://" + cfg.host + ":8443" }

type invitation struct {
	Core    string    `json:"core"`
	Role    string    `json:"role"`
	ID      uuid.UUID `json:"worker_id"`
	Expires time.Time `json:"expires"`
	CA      []byte    `json:"ca_der"`
	Seed    []byte    `json:"secret"`
}

type grant struct {
	Core     string    `json:"core"`
	Role     string    `json:"role"`
	ID       uuid.UUID `json:"worker_id"`
	Expires  time.Time `json:"expires"`
	Manifest [32]byte  `json:"manifest_sha256"`
}

type signingRequest struct {
	Role   string            `json:"role"`
	Ticket ed25519.PublicKey `json:"ticket"`
	CSR    []byte            `json:"csr"`
	Proof  []byte            `json:"proof"`
}

type signedWorker struct {
	Certificate []byte `json:"certificate"`
	Manifest    []byte `json:"manifest"`
}

type issuer struct {
	config       remoteConfig
	root, grants string
}

func ticketFile(root string, pub ed25519.PublicKey) string {
	return filepath.Join(root, hex.EncodeToString(pub)+".json")
}

func (s issuer) mint(role string, ttl time.Duration, now time.Time) (invitation, error) {
	w, ok := s.config.allowed[role]
	if !ok {
		return invitation{}, errors.New("role is not enabled for remote enrollment")
	}
	if ttl < time.Second || ttl > maxTTL {
		return invitation{}, errors.New("ttl must be between 1s and 1h")
	}
	ca, err := loadCA(filepath.Join(s.root, "authority"), now, false)
	if err != nil {
		return invitation{}, err
	}
	id, manifest, err := approvedFiles(filepath.Join(s.root, "core"), w)
	if err != nil {
		return invitation{}, err
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return invitation{}, err
	}
	g := grant{s.config.origin(), role, id, now.Add(ttl).UTC(), sha256.Sum256(manifest)}
	data, err := json.Marshal(g)
	if err != nil {
		return invitation{}, err
	}
	if err = write(ticketFile(s.grants, pub), data, 0600, -1); err != nil {
		return invitation{}, err
	}
	return invitation{g.Core, g.Role, id, g.Expires, ca.cert.Raw, key.Seed()}, nil
}

var errDenied = errors.New("invalid, expired or used invitation")

// Only the public ticket and a proof bound to this exact CSR cross the network.
// The gateway can't substitute its own key. The server supplies all X.509
// identity fields and never copies extensions from a request.
func (s issuer) redeem(req signingRequest, now time.Time) (signedWorker, error) {
	w, ok := s.config.allowed[req.Role]
	if !ok || len(req.Ticket) != ed25519.PublicKeySize || len(req.CSR) > 2048 || len(req.Proof) != ed25519.SignatureSize {
		return signedWorker{}, errDenied
	}
	path := ticketFile(s.grants, req.Ticket)
	data, err := os.ReadFile(path)
	if err != nil {
		return signedWorker{}, errDenied
	}
	var g grant
	if json.Unmarshal(data, &g) != nil || g.Role != w.role || g.Core != s.config.origin() || !now.Before(g.Expires) || g.Expires.After(now.Add(maxTTL)) || !ed25519.Verify(req.Ticket, req.CSR, req.Proof) {
		return signedWorker{}, errDenied
	}
	csr, err := x509.ParseCertificateRequest(req.CSR)
	if err != nil || csr.SignatureAlgorithm != x509.ECDSAWithSHA256 || len(csr.Extensions) != 0 || csr.CheckSignature() != nil {
		return signedWorker{}, errDenied
	}
	key, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return signedWorker{}, errDenied
	}
	id, body, err := approvedFiles(filepath.Join(s.root, "core"), w)
	if err != nil || id != g.ID || sha256.Sum256(body) != g.Manifest {
		return signedWorker{}, errDenied
	}
	ca, err := loadCA(filepath.Join(s.root, "authority"), now, false)
	if err != nil {
		return signedWorker{}, err
	}
	if err = s.consume(path, data); err != nil {
		return signedWorker{}, err
	}
	return s.issueWorker(ca, w, id, key, body, now)
}

func (s issuer) issueWorker(ca authority, w worker, id uuid.UUID, key *ecdsa.PublicKey, body []byte, now time.Time) (signedWorker, error) {
	template := &x509.Certificate{
		Subject: pkix.Name{CommonName: w.role}, NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(validity),
		KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:        []*url.URL{{Scheme: "urn", Opaque: "octoconv:worker:" + id.String()}},
	}
	cert, err := issue(template, ca.cert, key, ca.key)
	if err != nil {
		return signedWorker{}, fmt.Errorf("issue client leaf: %w", err)
	}
	// Keep only the public certificate for revocation if the remote node is lost.
	serial := template.SerialNumber.String()
	if err = write(filepath.Join(s.grants, serial+".crt"), cert, 0600, -1); err != nil {
		return signedWorker{}, err
	}
	log.Printf("issued %s certificate serial %s, expires %s", w.role, serial, template.NotAfter.UTC().Format(time.RFC3339))
	return signedWorker{cert, body}, nil
}

// Serialize the final check and removal across issuer processes. Multiple
// requests may have verified the same ticket before reaching this point.
// Persist the removal before signing, even if issuing the leaf then fails.
func (s issuer) consume(path string, verified []byte) error {
	dir, err := os.Open(s.grants)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	current, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(current, verified) {
		return errDenied
	}
	if err := os.Remove(path); err != nil {
		return errDenied
	}
	return dir.Sync()
}

// Only an archived remote leaf for an enabled role can request a successor.
// The caller supplies neither the role nor the identity of the new leaf.
func (s issuer) renew(req workerproto.Renewal, now time.Time) (signedWorker, error) {
	leaf, err := x509.ParseCertificate(req.PeerDER)
	if err != nil {
		return signedWorker{}, errDenied
	}
	w, ok := s.config.allowed[leaf.Subject.CommonName]
	if !ok {
		return signedWorker{}, errDenied
	}
	key, err := req.Validate(leaf, now)
	if err != nil {
		return signedWorker{}, errDenied
	}
	archived, err := os.ReadFile(filepath.Join(s.grants, leaf.SerialNumber.String()+".crt"))
	if err != nil {
		return signedWorker{}, errDenied
	}
	ca, err := loadCA(filepath.Join(s.root, "authority"), now, false)
	if err != nil {
		return signedWorker{}, err
	}
	id, old, err := revocationTarget(archived, ca.public)
	if err != nil || !old.Equal(leaf) {
		return signedWorker{}, errDenied
	}
	approved, _, err := approvedFiles(filepath.Join(s.root, "core"), w)
	if err != nil || approved != id {
		return signedWorker{}, errDenied
	}
	return s.issueWorker(ca, w, id, key, nil, now)
}

func (s issuer) expire(now time.Time) error {
	files, err := os.ReadDir(s.grants)
	if err != nil {
		return err
	}
	for _, file := range files {
		if !file.Type().IsRegular() || !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		path := filepath.Join(s.grants, file.Name())
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		var g grant
		if json.Unmarshal(data, &g) != nil || !now.Before(g.Expires) {
			if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

// The operator passes a public certificate, not a caller-selected worker ID.
func revokeLeaf(ctx context.Context, input io.Reader) error {
	data, err := io.ReadAll(io.LimitReader(input, maxMessage+1))
	if err != nil || len(data) > maxMessage {
		return errors.New("invalid public certificate")
	}
	roots, err := os.ReadFile("/identity/ca.crt")
	if err != nil {
		return err
	}
	id, leaf, err := revocationTarget(data, roots)
	if err != nil {
		return err
	}
	pool, err := db.Connect(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err = workerproto.NewRepo(pool).DenylistSerial(ctx, id, leaf.SerialNumber, fingerprint(leaf.RawIssuer)); err != nil {
		return err
	}
	log.Printf("revoked certificate %s for %s", leaf.SerialNumber, id)
	return nil
}

func revocationTarget(data, roots []byte) (uuid.UUID, *x509.Certificate, error) {
	invalid := errors.New("expected a client certificate from this installation")
	block, rest := pem.Decode(data)
	ca, _ := pem.Decode(roots)
	if ca == nil || block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		return uuid.Nil, nil, invalid
	}
	root, err := x509.ParseCertificate(ca.Bytes)
	if err != nil {
		return uuid.Nil, nil, invalid
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil || leaf.CheckSignatureFrom(root) != nil || len(leaf.URIs) != 1 {
		return uuid.Nil, nil, invalid
	}
	id, err := uuid.Parse(strings.TrimPrefix(leaf.URIs[0].String(), identityPrefix))
	if err != nil || id == uuid.Nil || !(identity{id: id}).matches(leaf) {
		return uuid.Nil, nil, invalid
	}
	return id, leaf, nil
}
