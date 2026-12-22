package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/tileforge/octoconv/internal/enrollment"
	"github.com/tileforge/octoconv/internal/workerproto"
)

const renewalSocket = "/join/renew/issuer.sock"

type exchange func(context.Context, signingRequest) (signedWorker, error)

// Both the public listener and Unix socket expose exactly one bounded request.
func enrollmentHandler(sign exchange) http.Handler {
	return issuerHandler(joinPath, sign)
}

func (s issuer) renewalHandler() http.Handler {
	return issuerHandler(workerproto.RenewalPath, func(_ context.Context, req workerproto.Renewal) (signedWorker, error) {
		return s.renew(req, time.Now())
	})
}

func issuerHandler[T, R any](path string, sign func(context.Context, T) (R, error)) http.Handler {
	slots := make(chan struct{}, 8)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost || r.RequestURI != path {
			http.NotFound(w, r)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		var req T
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMessage))
		dec.DisallowUnknownFields()
		if r.Header.Get("Content-Type") != "application/json" || dec.Decode(&req) != nil || dec.Decode(&struct{}{}) != io.EOF {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		result, err := sign(r.Context(), req)
		if errors.Is(err, errDenied) {
			http.Error(w, "request rejected", http.StatusForbidden)
			return
		}
		if err != nil {
			http.Error(w, "issuer unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	})
}

func runServer(ctx context.Context, ln net.Listener, handler http.Handler) error {
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 20 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
	done := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer done()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) && ctx.Err() != nil {
		return nil
	}
	return err
}

func listenIssuer(path string) (net.Listener, error) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(path, 0600); err == nil {
		err = os.Chown(path, nobody, -1)
	}
	if err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// Only renew has the authority key and private ticket store. Expose the Unix
// socket to the unprivileged relay via a read-only volume.
func (owner owners) serveIssuer(ctx context.Context, workers []worker) error {
	signer := issuer{owner.remote, "/provision", "/join/private"}
	if err := os.Chmod(signer.grants, 0700); err != nil {
		return err
	}
	if err := signer.expire(time.Now()); err != nil {
		return err
	}
	ln, err := listenIssuer(socketPath)
	if err != nil {
		return err
	}
	defer ln.Close()
	renewals, err := listenIssuer(renewalSocket)
	if err != nil {
		return err
	}
	defer renewals.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 4)
	if os.Getenv("WORKER_ENROLLMENT_ADMIN") == "true" {
		admin, err := listenIssuer(enrollment.Socket)
		if err != nil {
			return err
		}
		defer admin.Close()
		go func() { done <- runServer(ctx, admin, signer.adminHandler()) }()
	}
	go func() { done <- runServer(ctx, renewals, signer.renewalHandler()) }()
	go func() { done <- owner.runRenewal(ctx, signer.root, workers) }()
	go func() {
		done <- runServer(ctx, ln, enrollmentHandler(func(_ context.Context, r signingRequest) (signedWorker, error) {
			return signer.redeem(r, time.Now())
		}))
	}()
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ticker.C:
			if err := signer.expire(time.Now()); err != nil {
				log.Printf("cleaning expired invitations: %v", err)
			}
		}
	}
}

func relay(path string) exchange {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	return func(ctx context.Context, req signingRequest) (signedWorker, error) {
		return requestLeaf(ctx, transport, "http://issuer", req)
	}
}

// Dedicated leaf, listener and restricted relay. Worker Protocol v2 continues
// to require a verified client certificate on every connection.
func serveGateway(ctx context.Context, host string) error {
	if !validHost(host) {
		return errors.New("enrollment is not configured")
	}
	dir := os.Getenv("ENROLL_TLS_DIR")
	if dir == "" {
		return errors.New("missing enrollment certificate directory")
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "public.crt"), filepath.Join(dir, "private.key"))
	if err != nil {
		return err
	}
	ln, err := tls.Listen("tcp", ":8444", &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}})
	if err != nil {
		return err
	}
	return runServer(ctx, ln, enrollmentHandler(relay(socketPath)))
}

func requestLeaf(ctx context.Context, transport http.RoundTripper, origin string, request signingRequest) (signedWorker, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return signedWorker{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+joinPath, bytes.NewReader(data))
	if err != nil {
		return signedWorker{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	// Use RoundTrip directly. Never redirect a one-time request.
	res, err := transport.RoundTrip(req)
	if err != nil {
		return signedWorker{}, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusForbidden {
		return signedWorker{}, errDenied
	}
	if res.StatusCode != http.StatusOK {
		return signedWorker{}, fmt.Errorf("enrollment returned HTTP %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxMessage+1))
	if err != nil || len(raw) > maxMessage {
		return signedWorker{}, errors.New("invalid enrollment response")
	}
	var result signedWorker
	if json.Unmarshal(raw, &result) != nil {
		return signedWorker{}, errors.New("invalid enrollment result")
	}
	return result, nil
}
