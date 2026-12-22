package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/enrollment"
)

func TestAdminInvitationBoundaries(t *testing.T) {
	s, _, _ := testIssuer(t)
	ctx, now := t.Context(), time.Now()
	id := uuid.MustParse(string(read(t, s.root, "core", "image.id")))
	other := uuid.MustParse(string(read(t, s.root, "core", "archive.id")))
	issue := enrollment.Request{Action: "issue", ID: id, TTL: 600}
	for _, ttl := range []int{-1, 0, 3601} {
		bad := issue
		bad.TTL = ttl
		if _, err := s.control(ctx, bad, now); !errors.Is(err, errDenied) {
			t.Fatal("invalid duration accepted")
		}
	}
	bad := issue
	bad.ID = uuid.New()
	if _, err := s.control(ctx, bad, now); !errors.Is(err, errDenied) {
		t.Fatal("unapproved identity accepted")
	}
	grant, err := s.control(ctx, issue, now)
	if err != nil {
		t.Fatal(err)
	}
	if grant.Ticket.Role != "image" || grant.Ticket.ID != id || !grant.Ticket.Expires.Equal(now.Add(10*time.Minute)) {
		t.Fatal("wrong role or TTL")
	}
	list := enrollment.Request{Action: "list", ID: id}
	view, err := s.control(ctx, list, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Inventory.Pending) != 1 || view.Inventory.Pending[0].Reference != grant.Reference || view.Ticket != nil {
		t.Fatal("bad inventory")
	}
	if raw, _ := json.Marshal(view); bytes.Contains(raw, []byte("secret")) || bytes.Contains(raw, []byte("ca_der")) {
		t.Fatal("credentials in inventory")
	}
	cancel := enrollment.Request{Action: "cancel", ID: other, Reference: grant.Reference}
	if _, err := s.control(ctx, cancel, now); !errors.Is(err, errDenied) {
		t.Fatal("foreign cancellation")
	}
	cancel.ID = id
	if _, err := s.control(ctx, cancel, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.redeem(makeRequest(t, *grant.Ticket), now); !errors.Is(err, errDenied) {
		t.Fatal("canceled invitation still usable")
	}
	if _, err := s.control(ctx, cancel, now); !errors.Is(err, errDenied) {
		t.Fatal("duplicate cancellation")
	}
	delete(s.config.allowed, "image")
	if _, err := s.control(ctx, issue, now); !errors.Is(err, errDenied) {
		t.Fatal("removed role accepted")
	}
}

func TestAdminRemoteCertificateScope(t *testing.T) {
	s, _, _ := testIssuer(t)
	ctx, now := t.Context(), time.Now()
	token, err := s.mint("image", time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := s.redeem(makeRequest(t, token), now)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(signed.Certificate)
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	serial := leaf.SerialNumber.String()
	delete(s.config.allowed, "image")
	reply, err := s.control(ctx, enrollment.Request{Action: "list", ID: token.ID}, now)
	if err != nil {
		t.Fatal(err)
	}
	v := reply.Inventory
	if v.Allowed || len(v.Pending) != 0 || len(v.Certificates) != 1 || v.Certificates[0].Serial != serial {
		t.Fatal("wrong archive")
	}
	lookup := enrollment.Request{Action: "lookup", ID: token.ID, Serial: serial}
	result, err := s.control(ctx, lookup, now)
	if err != nil || result.Issuer != fingerprint(leaf.RawIssuer) || result.Issuer != reply.Issuer {
		t.Fatal("wrong certificate")
	}
	lookup.ID = uuid.MustParse(string(read(t, s.root, "core", "archive.id")))
	if _, err := s.control(ctx, lookup, now); !errors.Is(err, errDenied) {
		t.Fatal("foreign certificate accepted")
	}
	lookup.ID = token.ID
	for _, str := range []string{"../other", "0", "00" + serial, "not-a-certificate", "-1"} {
		lookup.Serial = str
		if _, err := s.control(ctx, lookup, now); !errors.Is(err, errDenied) {
			t.Fatal("invalid serial accepted")
		}
	}
	if err := os.WriteFile(filepath.Join(s.grants, "1.crt"), signed.Certificate, 0600); err != nil {
		t.Fatal(err)
	}
	lookup.Serial = "1"
	if _, err := s.control(ctx, lookup, now); !errors.Is(err, errDenied) {
		t.Fatal("mislabeled archive accepted")
	}
}

func TestAdminNotOnEnrollmentRelay(t *testing.T) {
	s, _, _ := testIssuer(t)
	issue := enrollment.Request{Action: "issue", ID: uuid.MustParse(string(read(t, s.root, "core", "image.id"))), TTL: 60}
	raw, _ := json.Marshal(issue)
	for _, tc := range []struct {
		name    string
		handler http.Handler
		url     string
		code    int
	}{
		{"relay", enrollmentHandler(func(context.Context, signingRequest) (signedWorker, error) {
			t.Fatal("should not sign")
			return signedWorker{}, nil
		}), enrollment.Path, 404},
		{"wrong path", s.adminHandler(), joinPath, 404},
		{"admin", s.adminHandler(), enrollment.Path, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.url, bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			tc.handler.ServeHTTP(rec, req)
			if rec.Code != tc.code || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status %d", rec.Code)
			}
		})
	}
}
