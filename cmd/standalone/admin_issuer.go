package main

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/enrollment"
)

// Only the private administration socket serves this handler. The gateway
// retains its own one-route handler and cannot create invitations.
func (s issuer) adminHandler() http.Handler {
	return issuerHandler(enrollment.Path, func(ctx context.Context, req enrollment.Request) (enrollment.Reply, error) {
		return s.control(ctx, req, time.Now())
	})
}

func (s issuer) roleForID(id uuid.UUID) (string, error) {
	for _, w := range catalog {
		data, err := os.ReadFile(filepath.Join(s.root, "core", w.role+".id"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if string(data) == id.String() {
			return w.role, nil
		}
	}
	return "", errDenied
}

func (s issuer) control(ctx context.Context, req enrollment.Request, now time.Time) (enrollment.Reply, error) {
	var result enrollment.Reply
	if req.ID == uuid.Nil {
		return result, errDenied
	}
	role, err := s.roleForID(req.ID)
	if err != nil {
		return result, err
	}
	_, allowed := s.config.allowed[role]
	if req.Action == "issue" {
		if !allowed || req.TTL < 1 || req.TTL > 3600 {
			return result, errDenied
		}
		invite, err := s.mint(role, time.Duration(req.TTL)*time.Second, now)
		if err != nil {
			return result, err
		}
		if invite.ID != req.ID {
			return result, errDenied
		}
		pub := ed25519.NewKeyFromSeed(invite.Seed).Public().(ed25519.PublicKey)
		result.Reference = fingerprint([]byte(filepath.Base(ticketFile(s.grants, pub))))
		result.Ticket = &invite
		return result, nil
	}
	// Inventory and withdrawal stay available when an operator removes a role
	// from REMOTE_WORKERS. Only the public CA is needed here.
	roots, err := os.ReadFile(filepath.Join(s.root, "core", "ca.crt"))
	if err != nil {
		return result, err
	}
	block, _ := pem.Decode(roots)
	if block == nil || block.Type != "CERTIFICATE" {
		return result, errDenied
	}
	switch req.Action {
	case "list":
		ca, parseErr := x509.ParseCertificate(block.Bytes)
		if parseErr != nil {
			return result, errDenied
		}
		result.Issuer = fingerprint(ca.RawSubject)
		view := &enrollment.Inventory{ID: req.ID, Role: role, Core: s.config.origin(), Fingerprint: fingerprint(block.Bytes), Allowed: allowed,
			Pending: []enrollment.Pending{}, Certificates: []enrollment.Certificate{}}
		err = s.inventory(ctx, view, roots, now)
		result.Inventory = view
	case "cancel":
		err = s.cancelInvitation(ctx, req.ID, req.Reference, now)
	case "lookup":
		leaf, e := s.archived(roots, req.Serial)
		if e != nil {
			return result, e
		}
		if leaf.id != req.ID {
			return result, errDenied
		}
		result.Issuer = fingerprint(leaf.cert.RawIssuer)
	default:
		return result, errDenied
	}
	return result, err
}
