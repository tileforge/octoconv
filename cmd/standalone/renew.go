package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func renewCommand(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("worker renew", flag.ContinueOnError)
	dir := flags.String("identity", "worker-identity", "private worker join directory")
	watch := flags.Bool("watch", false, "check daily and retry failures hourly")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *dir == "" {
		return errors.New("expected worker renew --identity DIR [--watch]")
	}
	for {
		attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := renewIdentity(attempt, *dir, nil)
		cancel()
		if !*watch {
			return err
		}
		delay := 24 * time.Hour
		if err != nil {
			log.Printf("renewal failed, retrying in one hour: %v", err)
			delay = time.Hour
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
}

type remoteIdentity struct {
	pair   tls.Certificate
	leaf   *x509.Certificate
	roots  *x509.CertPool
	origin string
}

func readRemote(dir string) (remoteIdentity, error) {
	var result remoteIdentity
	ca, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		return result, err
	}
	block, rest := pem.Decode(ca)
	if block == nil || len(rest) != 0 || block.Type != "CERTIFICATE" {
		return result, errors.New("expected a single installation CA")
	}
	root, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !root.IsCA || root.CheckSignatureFrom(root) != nil {
		return result, errors.New("invalid installation CA")
	}
	result.roots = x509.NewCertPool()
	result.roots.AddCert(root)
	result.pair, err = tls.LoadX509KeyPair(filepath.Join(dir, "public.crt"), filepath.Join(dir, "private.key"))
	if err != nil {
		return result, err
	}
	result.leaf, err = x509.ParseCertificate(result.pair.Certificate[0])
	if err != nil {
		return result, err
	}
	if _, err = result.leaf.Verify(x509.VerifyOptions{Roots: result.roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return result, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "worker.id"))
	if err != nil {
		return result, err
	}
	id, err := uuid.Parse(string(raw))
	if err != nil || id == uuid.Nil || !(identity{id: id}).matches(result.leaf) {
		return result, errors.New("unexpected worker identity")
	}
	env, err := os.ReadFile(filepath.Join(dir, "worker.env"))
	if err != nil {
		return result, err
	}
	first, _, _ := strings.Cut(string(env), "\n")
	_, origin, _ := strings.Cut(first, "=")
	target, err := url.Parse(origin)
	if err != nil || !validHost(target.Hostname()) || origin != "https://"+target.Hostname()+":8443" {
		return result, errors.New("invalid worker origin")
	}
	for _, w := range catalog {
		if w.role == result.leaf.Subject.CommonName && bytes.Equal(env, workerEnv(w, invitation{ID: id, Core: origin})) {
			result.origin = origin
			return result, nil
		}
	}
	return result, errors.New("unexpected worker configuration")
}

func renewIdentity(ctx context.Context, dir string, dial dialFunc) error {
	lock, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	info, err := lock.Stat()
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("expected a private identity directory (mode 0700)")
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("lock identity: %w", err)
	}
	current, err := readRemote(dir)
	if err != nil {
		return err
	}
	if time.Until(current.leaf.NotAfter) > renewBefore {
		log.Printf("certificate valid until %s, renewal not due", current.leaf.NotAfter.UTC().Format(time.RFC3339))
		return nil
	}
	old, ok := current.pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return errors.New("unexpected client key")
	}
	next := "renew-" + current.leaf.SerialNumber.String()
	gen := filepath.Join(dir, next)
	if err = privateGeneration(gen); err != nil {
		return err
	}
	key, secret, err := pendingKey(gen)
	if err != nil {
		return err
	}
	if err = lock.Sync(); err != nil {
		return err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		return err
	}
	req := workerproto.Renewal{CSR: csr}
	req.Proof, err = ecdsa.SignASN1(rand.Reader, old, req.Digest(current.leaf))
	if err != nil {
		return err
	}
	tr := &http.Transport{DialContext: dial, TLSClientConfig: &tls.Config{RootCAs: current.roots, Certificates: []tls.Certificate{current.pair}, MinVersion: tls.VersionTLS13}}
	defer tr.CloseIdleConnections()
	public, err := workerproto.ExchangeRenewal(ctx, tr, current.origin, req)
	if err != nil {
		return err
	}
	pair, err := tls.X509KeyPair(public, secret)
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || !bytes.Equal(leaf.RawSubject, current.leaf.RawSubject) || len(leaf.URIs) != 1 ||
		leaf.URIs[0].String() != current.leaf.URIs[0].String() || leaf.IsCA || !leaf.NotAfter.After(current.leaf.NotAfter) ||
		leaf.SerialNumber.Cmp(current.leaf.SerialNumber) == 0 {
		return errors.New("unexpected replacement identity")
	}
	if _, err = leaf.Verify(x509.VerifyOptions{Roots: current.roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return err
	}
	if err = write(filepath.Join(gen, "public.crt"), public, 0400, -1); err != nil {
		return err
	}
	if err = syncDir(gen); err != nil {
		return err
	}
	if err = publishIdentity(dir, next); err != nil {
		return err
	}
	log.Printf("renewed %s certificate serial %s, expires %s", leaf.Subject.CommonName, leaf.SerialNumber, leaf.NotAfter.UTC().Format(time.RFC3339))
	return nil
}

// Persist the pending key before contacting Core. If the response is lost,
// a later run proves possession of the same key and receives the same leaf.
func pendingKey(gen string) (*ecdsa.PrivateKey, []byte, error) {
	path := filepath.Join(gen, "private.key")
	if info, err := os.Lstat(path); err == nil && (!info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0) {
		return nil, nil, errors.New("expected a private pending key")
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		key, secret, err := privateKey()
		if err != nil {
			return nil, nil, err
		}
		if err = write(path, secret, 0400, -1); err != nil {
			return nil, nil, err
		}
		return key, secret, syncDir(gen)
	}
	if err != nil {
		return nil, nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, nil, errors.New("invalid pending key")
	}
	value, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := value.(*ecdsa.PrivateKey)
	if err != nil || !ok {
		return nil, nil, errors.New("invalid pending key")
	}
	return key, raw, nil
}

func privateGeneration(gen string) error {
	if err := os.Mkdir(gen, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := os.Lstat(gen)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("expected private generation directory")
	}
	return nil
}

func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func replaceLink(dir, name, target string) error {
	tmp := filepath.Join(dir, ".link-"+uuid.NewString())
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Rename(tmp, filepath.Join(dir, name))
}

// Upgrade the original flat join layout without changing worker.env.
// Every intermediate path still resolves to the old pair until the single
// rename of current. Only the real worker's HELLO retires the old serial.
func publishIdentity(dir, next string) error {
	prev, err := os.Readlink(filepath.Join(dir, "current"))
	if os.IsNotExist(err) {
		prev = "initial"
		first := filepath.Join(dir, prev)
		if err = privateGeneration(first); err != nil {
			return err
		}
		for _, name := range []string{"public.crt", "private.key"} {
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return err
			}
			if err = write(filepath.Join(first, name), raw, 0400, -1); err != nil {
				return err
			}
		}
		if err = syncDir(first); err != nil {
			return err
		}
		if err = replaceLink(dir, "current", prev); err != nil {
			return err
		}
		if err = syncDir(dir); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if prev == "initial" {
		for _, name := range []string{"public.crt", "private.key"} {
			if err = replaceLink(dir, name, filepath.Join("current", name)); err != nil {
				return err
			}
		}
		if err = syncDir(dir); err != nil {
			return err
		}
	}
	if err = replaceLink(dir, "current", next); err != nil {
		return err
	}
	return syncDir(dir)
}
