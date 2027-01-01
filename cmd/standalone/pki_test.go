package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

func installation(t *testing.T) (string, owners, time.Time) {
	t.Helper()
	root := t.TempDir()
	dirs := []string{"authority", "ui-ca", "core", "storage", "api", "object", "db"}
	for _, w := range catalog {
		dirs = append(dirs, w.role)
	}
	for _, d := range dirs {
		if err := os.Mkdir(filepath.Join(root, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	return root, owners{app: os.Geteuid(), appGID: os.Getegid(), store: os.Geteuid()}, time.Now().UTC().Truncate(time.Second)
}

func read(t *testing.T, root string, names ...string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.Join(names...)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func verifyLeaf(t *testing.T, root, role string, now time.Time, usage x509.ExtKeyUsage, name string) *x509.Certificate {
	t.Helper()
	dir := filepath.Join(root, role, "current")
	file := filepath.Join(dir, "private.key")
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0400 {
		t.Fatalf("key mode = %v", info.Mode())
	}
	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "public.crt"), file)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(read(t, root, role, "ca.crt")) {
		t.Fatal("missing root")
	}
	if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, DNSName: name, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{usage}}); err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestStandaloneUITrust(t *testing.T) {
	root, owner, now := installation(t)
	bootstrap := func() error { return owner.provision(root, catalog[:1], now, true) }
	if err := bootstrap(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "ui-ca")
	check := func() {
		t.Helper()
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 1 || files[0].Name() != "ca.crt" ||
			!bytes.Equal(read(t, dir, "ca.crt"), read(t, root, "storage", "ca.crt")) {
			t.Fatal("UI must receive only the public storage CA")
		}
	}
	check()
	// Simulate upgrading an installation with no UI trust volume.
	file := filepath.Join(dir, "ca.crt")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := bootstrap(); err != nil {
		t.Fatal(err)
	}
	check()
	if err := write(file, []byte("unexpected CA"), 0444, -1); err != nil {
		t.Fatal(err)
	}
	if err := bootstrap(); err == nil {
		t.Fatal("accepted an unexpected trust anchor")
	}
}

func TestProvisionAll(t *testing.T) {
	root, owner, now := installation(t)
	if err := owner.provision(root, catalog, now, true); err != nil {
		t.Fatal(err)
	}
	if stat, err := os.Stat(filepath.Join(root, "authority", "authority.pem")); err != nil || stat.Mode().Perm() != 0600 {
		t.Fatal("CA must be private")
	}
	keys := map[string]bool{}
	record := func(cert *x509.Certificate) {
		t.Helper()
		key := string(cert.RawSubjectPublicKeyInfo)
		if keys[key] {
			t.Fatal("private key reused between services")
		}
		keys[key] = true
	}
	record(verifyLeaf(t, root, "core", now, x509.ExtKeyUsageServerAuth, "core"))
	record(verifyLeaf(t, root, "storage", now, x509.ExtKeyUsageServerAuth, "files.localhost"))
	seen := map[uuid.UUID]bool{}
	for _, w := range catalog {
		id, body, err := approvedFiles(filepath.Join(root, "core"), w)
		if err != nil {
			t.Fatal(err)
		}
		if seen[id] || !bytes.Equal(body, read(t, root, w.role, "manifest.json")) {
			t.Fatalf("wrong approval for %s", w.role)
		}
		seen[id] = true
		leaf := verifyLeaf(t, root, w.role, now, x509.ExtKeyUsageClientAuth, "")
		if string(read(t, root, w.role, "worker.id")) != id.String() || len(leaf.URIs) != 1 || leaf.URIs[0].String() != identityPrefix+id.String() {
			t.Fatalf("wrong worker SAN for %s", w.role)
		}
		record(leaf)
	}
}

func TestRestartAndRenewal(t *testing.T) {
	root, owner, now := installation(t)
	workers := catalog[:1]
	if err := owner.provision(root, workers, now, true); err != nil {
		t.Fatal(err)
	}
	snapshot := map[string][]byte{}
	for _, path := range []string{"api/salt", "db/password", "object/password", "authority/authority.pem", "archive/worker.id", "archive/current/private.key", "archive/current/public.crt", "archive/manifest.json"} {
		snapshot[path] = read(t, root, path)
	}
	if err := owner.provision(root, workers, now.Add(time.Hour), true); err != nil {
		t.Fatal(err)
	}
	for path, b := range snapshot {
		if !bytes.Equal(b, read(t, root, path)) {
			t.Fatalf("restart changed %s", path)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "image", "worker.id")); !os.IsNotExist(err) {
		t.Fatal("disabled worker provisioned")
	}
	if err := owner.provision(root, catalog, now, false); err == nil {
		t.Fatal("renewal granted a new worker")
	}
	after := now.Add(validity - renewBefore + time.Hour)
	if err := owner.provision(root, workers, after, false); err != nil {
		t.Fatal(err)
	}
	for path, b := range snapshot {
		rotated := path == "archive/current/private.key" || path == "archive/current/public.crt"
		if bytes.Equal(b, read(t, root, path)) == rotated {
			t.Fatalf("wrong rotation for %s", path)
		}
	}
	cert := verifyLeaf(t, root, "archive", after, x509.ExtKeyUsageClientAuth, "")
	if cert.NotAfter.Before(after.Add(validity - time.Minute)) {
		t.Fatal("renewed certificate lifetime too short")
	}
	if err := owner.provision(root, catalog, after, true); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(snapshot["archive/worker.id"], read(t, root, "archive", "worker.id")) {
		t.Fatal("adding profile changed archive identity")
	}
}

func TestRefuseDamagedInstallation(t *testing.T) {
	for _, path := range []string{"core/ca.crt", "core/archive.id", "archive/worker.id", "archive/manifest.json", "archive/current/private.key", "authority/authority.pem", "api/salt", "db/password", "object/password"} {
		t.Run(path, func(t *testing.T) {
			root, owner, now := installation(t)
			if err := owner.provision(root, catalog[:1], now, true); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(root, path)
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if path == "core/archive.id" || path == "archive/worker.id" || path == "archive/manifest.json" {
				if err := os.WriteFile(file, []byte("unapproved"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := owner.provision(root, catalog[:1], now, true); err == nil {
				t.Fatalf("accepted changed or missing %s", path)
			}
		})
	}
}

func TestProfileSelection(t *testing.T) {
	for _, tc := range []struct {
		profiles string
		count    int
	}{
		{"", 1}, {"archive", 1}, {"image,cad,image", 6},
		{"cad-fingerprint", 2}, {"cad,cad-fingerprint", 6},
		{"caddraw-diff", 2}, {"cad-diff,caddraw-diff", 3}, {"cad-drawing", 2}, {"cad,cad-drawing", 6}, {"cad-repair", 2}, {"cad,cad-repair", 6}, {"cad-diff", 2}, {"cad,cad-diff", 6}, {"document-template", 2}, {"document,document-template", 3}, {"document-pdf", 2}, {"document,document-render,document-pdf", 4}, {"av-storyboard", 2}, {"av,av-render,av-storyboard", 4}, {"image-render", 2}, {"image,image-render", 3},
		{"av-optimize", 2}, {"av,av-render,av-storyboard,av-optimize", 5},
		{"image-render,av-render,document-render,html-render,ocr-render,pandoc-render,tectonic-render", 8},
		{"ui", 1}, {"ui,image,cad,audio", 7}, {"ui,unknown", 0},
		{"html,av,ocr,image,audio,probe,pandoc,tectonic,cad", 13},
		{"untrusted", 0}, {"../cad", 0}, {"document", 2}, {"imagepdf", 2},
		{"antivirus", 2}, {"image-optimize", 2}, {"document-optimize", 2}, {"image-optimize,document-optimize", 3}, {"image-cutout", 2}, {"image,image-render,image-cutout", 4}, {"diagram", 2}, {"diagram,tabular", 3}, {"tabular", 2}, {"ocr-searchable", 2}, {"ocr,ocr-searchable,ocr-render,tabular", 5}, {"docparse", 2}, {"ui,docparse,ocr,document", 4},
		{"document,imagepdf", 3}, {"ui,document,imagepdf", 3},
	} {
		t.Run("profiles="+tc.profiles, func(t *testing.T) {
			got, err := selected(tc.profiles)
			if (err != nil) != (tc.count == 0) || len(got) != tc.count {
				t.Fatalf("%q: %d, %v", tc.profiles, len(got), err)
			}
		})
	}
}

func TestExistingWorkerVolumeMustSurvive(t *testing.T) {
	root, owner, now := installation(t)
	if err := owner.provision(root, catalog[:1], now, true); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "archive")
	if err := os.Rename(dir, dir+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := owner.provision(root, catalog[:1], now, true); err == nil {
		t.Fatal("lost volume silently restored")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("credentials recreated")
	}
}

func TestInterruptedProvisionReusesPendingID(t *testing.T) {
	root, owner, now := installation(t)
	dir := filepath.Join(root, "archive")
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := owner.provision(root, catalog[:1], now, true); err == nil {
		t.Fatal("expected missing volume")
	}
	id := read(t, root, "authority", "archive.id.pending")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := owner.provision(root, catalog[:1], now, true); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(id, read(t, root, "archive", "worker.id")) || !bytes.Equal(id, read(t, root, "authority", "archive.id")) {
		t.Fatal("retry changed pending ID")
	}
}

func TestRenewalIsolatesBrokenRole(t *testing.T) {
	root, owner, now := installation(t)
	if err := owner.provision(root, catalog[:2], now, true); err != nil {
		t.Fatal(err)
	}
	original := verifyLeaf(t, root, "image", now, x509.ExtKeyUsageClientAuth, "")
	if err := os.Remove(filepath.Join(root, "archive", "current", "private.key")); err != nil {
		t.Fatal(err)
	}
	after := now.Add(validity - renewBefore + time.Hour)
	if err := owner.provision(root, catalog[:2], after, false); err == nil {
		t.Fatal("missing key should fail")
	}
	replacement := verifyLeaf(t, root, "image", after, x509.ExtKeyUsageClientAuth, "")
	id := string(read(t, root, "image", "worker.id"))
	previous := read(t, root, "core", "manifests", id, "rotations", replacement.SerialNumber.String())
	if string(previous) != original.SerialNumber.String() {
		t.Fatal("wrong rotation link")
	}
}

func TestCADManifestPreservesV1Approval(t *testing.T) {
	root, owner, now := installation(t)
	workers, err := selected("cad")
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.provision(root, workers, now, true); err != nil {
		t.Fatal(err)
	}
	core := filepath.Join(root, "core")
	var w worker
	for _, candidate := range workers {
		if candidate.role == "cad-convert" {
			w = candidate
		}
	}
	id, body, err := approvedFiles(core, w)
	if err != nil || bytes.Equal(body, cadConvertV1) || !bytes.Contains(body, []byte(`"glb"`)) {
		t.Fatal("new installation did not select the GLB manifest")
	}
	for _, file := range []string{filepath.Join(core, "manifests", id.String(), "manifest.json"), filepath.Join(root, w.role, "manifest.json")} {
		if err := write(file, cadConvertV1, 0444, -1); err != nil {
			t.Fatal(err)
		}
	}
	for _, create := range []bool{true, false} {
		if err := owner.provision(root, workers, now, create); err != nil {
			t.Fatal(err)
		}
		_, unchanged, err := approvedFiles(core, w)
		if err != nil || !bytes.Equal(unchanged, cadConvertV1) {
			t.Fatal("existing approval changed")
		}
	}
	if _, err := trustedManifest(w, append(bytes.Clone(cadConvertV1), ' ')); err == nil {
		t.Fatal("accepted modified v1 manifest")
	}
	if _, err := trustedManifest(catalog[0], cadConvertV1); err == nil {
		t.Fatal("accepted a CAD manifest for another role")
	}
}

func TestCADPendingV1ManifestSurvivesUpgrade(t *testing.T) {
	root, owner, now := installation(t)
	workers, err := selected("cad")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate interruption after the core manifest was installed, before
	// the worker volume and authority completion marker were written.
	id := uuid.NewString()
	role := "cad-convert"
	if err := write(filepath.Join(root, "authority", role+".id.pending"), []byte(id), 0600, -1); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "core", "manifests", id)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := write(filepath.Join(dir, "manifest.json"), cadConvertV1, 0444, -1); err != nil {
		t.Fatal(err)
	}
	if err := owner.provision(root, workers, now, true); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(t, root, role, "manifest.json"), cadConvertV1) || string(read(t, root, "authority", role+".id")) != id {
		t.Fatal("interrupted approval changed on resume")
	}
}

func TestSearchSecretsOnUpgrade(t *testing.T) {
	root, owner, now := installation(t)
	bootstrap := func() error { return owner.provision(root, catalog[:1], now, true) }
	t.Setenv("PROVISION_SEARCH", "")
	if err := bootstrap(); err != nil {
		t.Fatal(err)
	}
	db := read(t, root, "db/password")
	for _, dir := range []string{"search", "search-db", "search-api"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PROVISION_SEARCH", "true")
	if err := bootstrap(); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Stat(filepath.Join(root, "search-api"))
	if err != nil {
		t.Fatal(err)
	}
	stat := dir.Sys().(*syscall.Stat_t)
	if dir.Mode().Perm() != 0700 || int(stat.Uid) != owner.app || int(stat.Gid) != owner.appGID {
		t.Fatalf("unsafe socket directory: %s %d:%d", dir.Mode(), stat.Uid, stat.Gid)
	}
	token, password := read(t, root, "search/token"), read(t, root, "search-db/password")
	if len(token) != 64 || len(password) != 64 || bytes.Equal(token, password) || bytes.Equal(password, db) {
		t.Fatal("expected independent Search credentials")
	}
	if err := bootstrap(); err != nil {
		t.Fatal(err)
	}
	for path, expected := range map[string][]byte{
		"search/token": token, "search-db/password": password, "db/password": db,
	} {
		if !bytes.Equal(read(t, root, path), expected) {
			t.Fatalf("rotated %s on restart", path)
		}
	}
}
