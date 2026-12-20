package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func fingerprint(der []byte) string { return fmt.Sprintf("%x", sha256.Sum256(der)) }

func workerCommand(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "renew" {
		return renewCommand(ctx, args[1:])
	}
	if len(args) >= 2 && args[0] == "token" && args[1] == "create" {
		flags := flag.NewFlagSet("worker token create", flag.ContinueOnError)
		kind := flags.String("type", "", "worker role (cad means cad-render)")
		ttl := flags.Duration("ttl", 10*time.Minute, "single-use lifetime, 1s to 1h")
		if err := flags.Parse(args[2:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New("unexpected token arguments")
		}
		cfg, _, err := deployment(nil, os.Getenv("WORKER_PUBLIC_HOST"), os.Getenv("REMOTE_WORKERS"))
		if err != nil {
			return err
		}
		signer := issuer{cfg, "/provision", "/join/private"}
		token, err := signer.mint(roleName(*kind), *ttl, time.Now())
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Role %s, expires %s\nCA fingerprint (SHA-256) %s\n", token.Role, token.Expires.Format(time.RFC3339), fingerprint(token.CA))
		return json.NewEncoder(os.Stdout).Encode(token)
	}
	if len(args) > 0 && args[0] == "join" {
		flags := flag.NewFlagSet("worker join", flag.ContinueOnError)
		core := flags.String("core", "", "https://<worker-host>:8443")
		file := flags.String("token-file", "", "path to a private invitation file")
		pin := flags.String("ca-fingerprint", "", "trusted SHA-256 of CA certificate DER")
		dir := flags.String("out", "worker-identity", "new directory for this worker")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New("unexpected join arguments")
		}
		token, err := readInvitation(*file)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		serial, err := join(ctx, token, *core, *pin, *dir, nil)
		if err != nil {
			return err
		}
		fmt.Printf("Enrolled %s (%s), certificate serial %s. Mount %s at /identity read-only.\n", token.Role, token.ID, serial, *dir)
		return nil
	}
	return errors.New("usage: octoconv worker token create --type ROLE [--ttl 10m] | worker join --core URL --token-file PATH --ca-fingerprint SHA256 [--out DIR] | worker renew [--identity DIR] [--watch]")
}

func readInvitation(path string) (invitation, error) {
	f, err := os.Open(path)
	if err != nil {
		return invitation{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return invitation{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > maxMessage {
		return invitation{}, errors.New("expected a private, regular token file (mode 0600)")
	}
	var token invitation
	data, err := io.ReadAll(io.LimitReader(f, maxMessage+1))
	if err != nil || len(data) > maxMessage || json.Unmarshal(data, &token) != nil || len(token.Seed) != ed25519.SeedSize {
		return invitation{}, errDenied
	}
	return token, nil
}

func verifyInvitation(token invitation, core, pin string) (worker, *x509.CertPool, string, error) {
	target, err := url.Parse(core)
	if err != nil || !validHost(target.Hostname()) || core != "https://"+target.Hostname()+":8443" || core != token.Core {
		return worker{}, nil, "", errors.New("core must match the invitation HTTPS origin on port 8443")
	}
	if !token.Expires.After(time.Now()) || len(token.Seed) != ed25519.SeedSize || token.ID == uuid.Nil {
		return worker{}, nil, "", errDenied
	}
	if len(pin) != sha256.Size*2 || fingerprint(token.CA) != strings.ToLower(pin) {
		return worker{}, nil, "", errors.New("CA fingerprint mismatch")
	}
	ca, err := x509.ParseCertificate(token.CA)
	if err != nil || !ca.IsCA || ca.CheckSignatureFrom(ca) != nil {
		return worker{}, nil, "", errors.New("invalid invitation CA")
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	for _, w := range catalog {
		if w.role == token.Role {
			return w, pool, target.Hostname(), nil
		}
	}
	return worker{}, nil, "", errDenied
}

type dialFunc func(context.Context, string, string) (net.Conn, error)

func join(ctx context.Context, token invitation, core, pin, out string, dial dialFunc) (string, error) {
	w, roots, host, err := verifyInvitation(token, core, pin)
	if err != nil {
		return "", err
	}
	// Reserve a private directory before spending the token. worker.env is
	// published last. Never overwrite existing credentials.
	if err = os.Mkdir(out, 0700); err != nil {
		return "", err
	}
	destination, err := os.OpenRoot(out)
	if err != nil {
		return "", err
	}
	defer destination.Close()
	ready := false
	var created []string
	defer func() {
		if ready {
			return
		}
		for _, name := range created {
			_ = destination.Remove(name)
		}
		_ = os.Remove(out)
	}()
	save := func(name string, data []byte) error {
		f, err := destination.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0400)
		if err != nil {
			return err
		}
		created = append(created, name)
		_, err = f.Write(data)
		if err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		return err
	}
	key, secret, err := privateKey()
	if err != nil {
		return "", err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		return "", err
	}
	signingKey := ed25519.NewKeyFromSeed(token.Seed)
	req := signingRequest{Role: w.role, Ticket: signingKey.Public().(ed25519.PublicKey), CSR: csr, Proof: ed25519.Sign(signingKey, csr)}
	gateway := &http.Transport{DialContext: dial, TLSClientConfig: &tls.Config{
		RootCAs: roots, ServerName: "join." + host, MinVersion: tls.VersionTLS13,
	}}
	defer gateway.CloseIdleConnections()
	result, err := requestLeaf(ctx, gateway, "https://"+host+":8444", req)
	if err != nil {
		return "", err
	}
	expected, err := manifests.ReadFile("manifests/" + w.file)
	if err != nil || !bytes.Equal(result.Manifest, expected) {
		return "", errors.New("unrecognized worker manifest")
	}
	pair, err := tls.X509KeyPair(result.Certificate, secret)
	if err != nil {
		return "", errors.New("unexpected client key pair")
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || !(identity{id: token.ID}).matches(cert) {
		return "", errors.New("unexpected worker identity")
	}
	if _, err = cert.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return "", err
	}

	// Establish and close a zero-slot session to check reachability and
	// authorization before publishing credentials on this machine.
	transport := &http.Transport{DialContext: dial, TLSClientConfig: &tls.Config{
		RootCAs: roots, Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13,
	}}
	defer transport.CloseIdleConnections()
	if err = checkSession(ctx, transport, token, expected); err != nil {
		return "", fmt.Errorf("worker session check: %w", err)
	}
	files := map[string][]byte{
		"public.crt": result.Certificate, "private.key": secret, "worker.id": []byte(token.ID.String()),
		"ca.crt":        pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: token.CA}),
		"manifest.json": expected,
	}
	for name, data := range files {
		if err = save(name, data); err != nil {
			return "", err
		}
	}
	if err = save("worker.env", workerEnv(w, token)); err != nil {
		return "", err
	}
	ready = true
	return cert.SerialNumber.String(), nil
}

func workerEnv(w worker, token invitation) []byte {
	prefix := strings.ToUpper(w.family) + "_PROTOCOL_"
	lines := []string{prefix + "CORE_URL=" + token.Core, prefix + "WORKER_ID=" + token.ID.String(),
		prefix + "CLIENT_CA=/identity/ca.crt", prefix + "CLIENT_CERT=/identity/public.crt",
		prefix + "CLIENT_KEY=/identity/private.key", prefix + "MANIFEST_PATH=/identity/manifest.json"}
	if w.family == "cad" {
		stack := "model"
		if strings.HasPrefix(w.role, "caddraw-") {
			stack = "drawing"
		}
		lines = append(lines, "CAD_STACK="+stack)
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

func checkSession(ctx context.Context, tr http.RoundTripper, token invitation, body []byte) error {
	const path = "/worker/v1/sessions"
	digest := fingerprint(body)
	hello := map[string]any{"protocol_version": workerproto.ProtocolVersion, "worker_id": token.ID, "manifest_sha256": digest, "free_slots": 0}
	if token.Role == "cad-render" {
		hello["extensions"] = map[string]string{"cad_render_manifest_sha256": digest}
	}
	data, err := json.Marshal(hello)
	if err != nil {
		return err
	}
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, token.Core+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	post.Header.Set("Content-Type", "application/json")
	res, err := tr.RoundTrip(post)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("HELLO returned HTTP %d", res.StatusCode)
	}
	var session struct {
		ID    uuid.UUID `json:"session_id"`
		Token string    `json:"session_token"`
	}
	err = json.NewDecoder(io.LimitReader(res.Body, maxMessage)).Decode(&session)
	if err != nil || session.ID == uuid.Nil || session.Token == "" {
		return errors.New("invalid HELLO response")
	}
	closeReq, err := http.NewRequestWithContext(ctx, http.MethodDelete, token.Core+path+"/"+session.ID.String(), strings.NewReader(`{"protocol_version":2}`))
	if err != nil {
		return err
	}
	closeReq.Header.Set("Content-Type", "application/json")
	closeReq.Header.Set("Authorization", "Bearer "+session.Token)
	closed, err := tr.RoundTrip(closeReq)
	if err != nil {
		return err
	}
	defer closed.Body.Close()
	if closed.StatusCode != http.StatusOK {
		return fmt.Errorf("close session returned HTTP %d", closed.StatusCode)
	}
	return nil
}
