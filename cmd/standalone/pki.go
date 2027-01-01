package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/workerproto"
)

const (
	identityPrefix = "urn:octoconv:worker:"
	validity       = 90 * 24 * time.Hour
	renewBefore    = workerproto.RenewBefore
	nobody         = 65534
	minioUser      = 65532
)

type authority struct {
	cert   *x509.Certificate
	key    *ecdsa.PrivateKey
	public []byte
}

type identity struct {
	name        string
	id          uuid.UUID
	uid         int
	external    string
	reconfigure bool
}

func privateKey() (*ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func issue(template, parent *x509.Certificate, public *ecdsa.PublicKey, signer *ecdsa.PrivateKey) ([]byte, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	template.SerialNumber = serial.Add(serial, big.NewInt(1))
	der, err := x509.CreateCertificate(rand.Reader, template, parent, public, signer)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}

// Services mount only their own credentials, read-only. Publish files after
// setting permissions in the offline issuer.
func write(path string, data []byte, mode fs.FileMode, owner int) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".new-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil && owner >= 0 && owner != os.Geteuid() {
		err = tmp.Chown(owner, -1)
	}
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Never accept an unexpected trust anchor, identity or manifest on restart.
func install(path string, data []byte, create bool) error {
	old, err := os.ReadFile(path)
	if create && errors.Is(err, fs.ErrNotExist) {
		return write(path, data, 0444, -1)
	}
	if err != nil {
		return err
	}
	if !bytes.Equal(old, data) {
		return fmt.Errorf("unexpected contents of %s", path)
	}
	return nil
}

func loadCA(dir string, now time.Time, create bool) (authority, error) {
	path := filepath.Join(dir, "authority.pem")
	data, err := os.ReadFile(path)
	if create && errors.Is(err, fs.ErrNotExist) {
		key, keyPEM, err := privateKey()
		if err != nil {
			return authority{}, err
		}
		template := &x509.Certificate{
			Subject:   pkix.Name{CommonName: "OctoConv standalone " + uuid.NewString()},
			NotBefore: now.Add(-5 * time.Minute), NotAfter: now.AddDate(10, 0, 0),
			KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
			BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true,
		}
		public, err := issue(template, template, &key.PublicKey, key)
		if err != nil {
			return authority{}, err
		}
		data = append(public, keyPEM...)
		if err = write(path, data, 0600, -1); err != nil {
			return authority{}, err
		}
	} else if err != nil {
		return authority{}, err
	}
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return authority{}, err
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return authority{}, err
	}
	key, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || !cert.IsCA || cert.CheckSignatureFrom(cert) != nil || now.Before(cert.NotBefore) || !cert.NotAfter.After(now.Add(validity)) {
		return authority{}, errors.New("standalone CA invalid or approaching expiry: rotate the trust anchor explicitly")
	}
	return authority{cert, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})}, nil
}

func (i identity) matches(cert *x509.Certificate) bool {
	if cert.IsCA || len(cert.ExtKeyUsage) != 1 {
		return false
	}
	if i.id == uuid.Nil {
		return cert.ExtKeyUsage[0] == x509.ExtKeyUsageServerAuth && len(cert.DNSNames) > 0 && cert.DNSNames[0] == i.name && len(cert.URIs) == 0
	}
	return cert.ExtKeyUsage[0] == x509.ExtKeyUsageClientAuth && len(cert.URIs) == 1 && cert.URIs[0].String() == identityPrefix+i.id.String() && len(cert.DNSNames) == 0
}

// The current link changes in a single rename. A reader always opens the
// certificate and key from the same immutable generation.
func (ca authority) ensureLeaf(dir string, i identity, now time.Time, create bool) error {
	if err := install(filepath.Join(dir, "ca.crt"), ca.public, create); err != nil {
		return err
	}
	var predecessor string
	link := filepath.Join(dir, "current")
	prev, err := os.Readlink(link)
	if err == nil {
		if id, parseErr := uuid.Parse(prev); parseErr != nil || id.String() != prev {
			return errors.New("invalid certificate generation")
		}
		pair, e := tls.LoadX509KeyPair(filepath.Join(dir, prev, "public.crt"), filepath.Join(dir, prev, "private.key"))
		if e != nil {
			return e
		}
		cert, e := x509.ParseCertificate(pair.Certificate[0])
		if e != nil {
			return e
		}
		if !i.matches(cert) || cert.CheckSignatureFrom(ca.cert) != nil || now.Before(cert.NotBefore) {
			return fmt.Errorf("unexpected identity for %s", i.name)
		}
		predecessor = cert.SerialNumber.String()
		// Adding or removing the optional remote hostname is an explicit
		// bootstrap action, never a reason to relax hostname verification.
		if i.id == uuid.Nil && !slices.Equal(cert.DNSNames, i.names()) {
			if !i.reconfigure {
				return fmt.Errorf("run bootstrap to change %s SANs", i.name)
			}
		} else if cert.NotAfter.After(now.Add(renewBefore)) {
			return nil
		}
	} else if !create || !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	key, keyPEM, err := privateKey()
	if err != nil {
		return err
	}
	template := &x509.Certificate{
		Subject: pkix.Name{CommonName: i.name}, NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(validity),
		KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true,
	}
	if i.id == uuid.Nil {
		template.DNSNames = i.names()
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	} else {
		template.URIs = []*url.URL{{Scheme: "urn", Opaque: "octoconv:worker:" + i.id.String()}}
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	leaf, err := issue(template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return err
	}
	next := uuid.NewString()
	gen := filepath.Join(dir, next)
	if err := os.Mkdir(gen, 0755); err != nil {
		return err
	}
	if err := write(filepath.Join(gen, "private.key"), keyPEM, 0400, i.uid); err != nil {
		return err
	}
	if err := write(filepath.Join(gen, "public.crt"), leaf, 0444, -1); err != nil {
		return err
	}
	// Only the offline issuer can publish this link. Core retires the old
	// serial on the successor's first successful HELLO, not at issue time.
	if predecessor != "" && i.id != uuid.Nil {
		receipts := filepath.Join(filepath.Dir(dir), "core", "manifests", i.id.String(), "rotations")
		if err = os.MkdirAll(receipts, 0755); err != nil {
			return err
		}
		if err = write(filepath.Join(receipts, template.SerialNumber.String()), []byte(predecessor), 0444, -1); err != nil {
			return err
		}
	}
	tmp := link + "-" + next
	if err := os.Symlink(next, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		return err
	}
	log.Printf("issued certificate for %s, expires %s", i.name, template.NotAfter.UTC().Format(time.RFC3339))
	// Keep the previous generation until clients have had time to reload.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if _, e := uuid.Parse(name); e == nil && entry.IsDir() && name != prev && name != next {
			if e = os.RemoveAll(filepath.Join(dir, name)); e != nil {
				return e
			}
		}
	}
	return nil
}

func (owner owners) secrets(root string, fresh bool) error {
	// Bootstrap creates the application secrets. The renewal container
	// has no mounts for these credentials and cannot recreate them.
	if err := ensureSecrets(root, fresh, "db/password", "object/password", "api/salt"); err != nil {
		return err
	}
	if os.Getenv("PROVISION_SEARCH") == "true" {
		// The optional overlay may first be enabled on an existing deployment.
		dir := filepath.Join(root, "search-api")
		if err := os.Chmod(dir, 0700); err != nil {
			return err
		}
		if err := os.Chown(dir, owner.app, owner.appGID); err != nil {
			return err
		}
		return ensureSecrets(root, true, "search/token", "search-db/password")
	}
	return nil
}

func ensureSecrets(root string, create bool, paths ...string) error {
	for _, path := range paths {
		name := filepath.Join(root, path)
		data, err := os.ReadFile(name)
		if create && errors.Is(err, fs.ErrNotExist) {
			var token [32]byte
			if _, err = rand.Read(token[:]); err != nil {
				return err
			}
			err = write(name, []byte(hex.EncodeToString(token[:])), 0444, -1)
		} else if err == nil {
			if _, e := hex.DecodeString(string(data)); e != nil || len(data) != 64 {
				return fmt.Errorf("invalid secret %s", path)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type owners struct {
	app, appGID, store int
	remote             remoteConfig
}

func (owner owners) provision(root string, workers []worker, now time.Time, create bool) error {
	state := filepath.Join(root, "authority")
	lock, err := os.Open(state)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	// Keep all initialization under the same lock as automatic renewal.
	marker := filepath.Join(state, "initialized")
	_, err = os.Stat(marker)
	fresh := create && errors.Is(err, fs.ErrNotExist)
	if err != nil && !fresh {
		return err
	}
	if create {
		if err := owner.secrets(root, fresh); err != nil {
			return err
		}
	}
	ca, err := loadCA(state, now, fresh)
	if err != nil {
		return err
	}
	// The UI only needs the public trust anchor. Older installations lack
	// this volume, so allow bootstrap to populate it even on an upgrade.
	if create {
		if err := install(filepath.Join(root, "ui-ca", "ca.crt"), ca.public, true); err != nil {
			return err
		}
	}
	core := filepath.Join(root, "core")
	if err = ca.ensureLeaf(core, identity{name: "core", uid: owner.app, external: owner.remote.host, reconfigure: create}, now, fresh); err != nil {
		return err
	}
	if err = ca.ensureLeaf(filepath.Join(root, "storage"), identity{name: "files.localhost", uid: owner.store, external: owner.remote.host, reconfigure: create}, now, fresh); err != nil {
		return err
	}
	if owner.remote.host != "" {
		gateway := identity{name: "enroll", uid: owner.app, external: "join." + owner.remote.host, reconfigure: create}
		issued := filepath.Join(state, "enroll.initialized")
		_, statErr := os.Stat(issued)
		first := create && errors.Is(statErr, fs.ErrNotExist)
		if err = ca.ensureLeaf(filepath.Join(root, "enroll"), gateway, now, first); err != nil {
			return err
		}
		if err = install(issued, ca.public, first); err != nil {
			return err
		}
	}
	var failures []error
	for _, w := range workers {
		if err := owner.provisionWorker(root, w, ca, now, create); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", w.role, err))
		}
	}
	if err := errors.Join(failures...); err != nil {
		return err
	}
	return install(marker, ca.public, fresh)
}

func (owner owners) provisionWorker(root string, w worker, ca authority, now time.Time, create bool) error {
	var err error
	state, core := filepath.Join(root, "authority"), filepath.Join(root, "core")
	path := filepath.Join(state, w.role+".id")
	raw, err := os.ReadFile(path)
	// Only a genuinely new role may get new credentials. A lost
	// credential volume for an existing ID is a restore operation.
	newRole := create && errors.Is(err, fs.ErrNotExist)
	pending := path + ".pending"
	if newRole {
		// The final authority ID is the completion marker. Reuse the
		// pending ID on retry, including after a partially written volume.
		raw, err = os.ReadFile(pending)
		if errors.Is(err, fs.ErrNotExist) {
			if _, e := os.Stat(filepath.Join(core, w.role+".id")); !errors.Is(e, fs.ErrNotExist) {
				return fmt.Errorf("missing authority ID for %s", w.role)
			}
			raw = []byte(uuid.NewString())
			err = write(pending, raw, 0600, -1)
		}
	}
	if err != nil {
		return err
	}
	id, err := uuid.Parse(string(raw))
	if err != nil || id == uuid.Nil || id.String() != string(raw) {
		return fmt.Errorf("invalid identity for %s", w.role)
	}
	dir := filepath.Join(root, w.role)
	md := filepath.Join(core, "manifests", id.String())
	// A pending role can already have an approved manifest on disk.
	// Select the current default only before that first write.
	body, err := os.ReadFile(filepath.Join(md, "manifest.json"))
	if newRole && errors.Is(err, fs.ErrNotExist) {
		body, err = manifests.ReadFile("manifests/" + w.file)
	} else if err == nil {
		body, err = trustedManifest(w, body)
	}
	if err != nil {
		return err
	}
	if newRole {
		if err = os.MkdirAll(md, 0755); err != nil {
			return err
		}
	}
	for path, data := range map[string][]byte{
		filepath.Join(core, w.role+".id"):  raw,
		filepath.Join(md, "manifest.json"): body,
	} {
		if err = install(path, data, newRole); err != nil {
			return err
		}
	}
	remoteOnly := filepath.Join(state, w.role+".remote-only")
	if owner.remote.only[w.role] {
		if newRole {
			if err = install(remoteOnly, raw, true); err != nil {
				return err
			}
		}
	} else {
		// Only roles created without a local replica may gain one later.
		// A missing volume for a previously local worker still fails closed.
		_, statErr := os.Stat(remoteOnly)
		firstLocal := newRole || (create && statErr == nil)
		if err = install(filepath.Join(dir, "worker.id"), raw, firstLocal); err != nil {
			return err
		}
		if err = install(filepath.Join(dir, "manifest.json"), body, firstLocal); err != nil {
			return err
		}
		if err = ca.ensureLeaf(dir, identity{name: w.role, id: id, uid: owner.app}, now, firstLocal); err != nil {
			return err
		}
		if create && statErr == nil {
			if err = os.Remove(remoteOnly); err != nil {
				return err
			}
		}
	}
	if newRole {
		if err = os.Rename(pending, path); err != nil {
			return err
		}
	}
	return nil
}

func (owner owners) runRenewal(ctx context.Context, root string, workers []worker) error {
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		if err := owner.provision(root, workers, time.Now(), false); err != nil {
			log.Printf("certificate renewal: %v", err)
			ticker.Reset(time.Hour)
		} else {
			ticker.Reset(24 * time.Hour)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
