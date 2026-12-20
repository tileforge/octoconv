package workerproto

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	RenewalPath = "/standalone/v1/certificates/renew"
	RenewBefore = 30 * 24 * time.Hour
	maxRenewal  = 16 << 10
)

// Only Core fills in PeerDER, from the authenticated TLS connection.
type Renewal struct {
	CSR     []byte `json:"csr"`
	Proof   []byte `json:"proof"`
	PeerDER []byte `json:"peer_der,omitempty"`
}

type RenewalResult struct {
	Certificate []byte `json:"certificate"`
}

var ErrRenewalDenied = errors.New("certificate renewal denied")

// Bind the replacement CSR to this particular leaf. The isolated issuer
// verifies possession of both private keys even though Core terminates TLS.
func (req Renewal) Digest(leaf *x509.Certificate) []byte {
	h := sha256.New()
	h.Write([]byte("octoconv/standalone/renew/v1\x00"))
	h.Write(leaf.Raw)
	h.Write(req.CSR)
	return h.Sum(nil)
}

func (req Renewal) Validate(leaf *x509.Certificate, now time.Time) (*ecdsa.PublicKey, error) {
	old, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || old.Curve != elliptic.P256() || now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) ||
		leaf.NotAfter.After(now.Add(RenewBefore)) || len(req.CSR) > 2048 || len(req.Proof) > 128 ||
		!ecdsa.VerifyASN1(old, req.Digest(leaf), req.Proof) {
		return nil, ErrRenewalDenied
	}
	csr, err := x509.ParseCertificateRequest(req.CSR)
	if err != nil || csr.SignatureAlgorithm != x509.ECDSAWithSHA256 || len(csr.Extensions) != 0 || csr.CheckSignature() != nil {
		return nil, ErrRenewalDenied
	}
	key, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() || old.Equal(key) {
		return nil, ErrRenewalDenied
	}
	return key, nil
}

// SetRenewalSocket enables the optional Standalone route only on the worker
// mTLS listener. The enrollment relay has no access to this socket.
func (h *Handler) SetRenewalSocket(path string) {
	h.renewalTransport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}, IdleConnTimeout: 15 * time.Second}
}

// ExchangeRenewal uses the caller's pinned mTLS or Unix transport directly.
// Neither hop follows redirects.
func ExchangeRenewal(ctx context.Context, tr http.RoundTripper, origin string, req Renewal) ([]byte, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+RenewalPath, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	post.Header.Set("Content-Type", "application/json")
	res, err := tr.RoundTrip(post)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusForbidden {
		return nil, ErrRenewalDenied
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("renewal returned HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxRenewal+1))
	var result RenewalResult
	if err != nil || len(data) > maxRenewal || json.Unmarshal(data, &result) != nil || len(result.Certificate) == 0 {
		return nil, errors.New("invalid renewal response")
	}
	return result.Certificate, nil
}

func (h *Handler) handleRenewal(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	leaf, ok := peerLeaf(w, r)
	if !ok {
		return
	}
	if len(r.TLS.VerifiedChains) == 0 || r.Header.Get("Content-Type") != "application/json" {
		writeCode(w, http.StatusForbidden, "unauthorized")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRenewal)
	var req Renewal
	if !decodeBody(w, r, &req) {
		return
	}
	if len(req.PeerDER) != 0 {
		writeCode(w, http.StatusBadRequest, "invalid_message")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	cert, err := h.renew(ctx, leaf, req)
	if errors.Is(err, ErrRenewalDenied) {
		writeCode(w, http.StatusForbidden, "unauthorized")
		return
	}
	if err != nil {
		writeCode(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	writeJSON(w, http.StatusOK, RenewalResult{Certificate: cert})
}

func (h *Handler) renew(ctx context.Context, leaf *x509.Certificate, req Renewal) ([]byte, error) {
	id, err := workerIDFromLeaf(leaf)
	if err != nil {
		return nil, ErrRenewalDenied
	}
	key, err := req.Validate(leaf, time.Now())
	if err != nil {
		return nil, err
	}
	serial, issuer := leaf.SerialNumber.String(), issuerSHA256(leaf)
	var der []byte
	err = pgx.BeginFunc(ctx, h.repo.pool, func(tx pgx.Tx) error {
		// Serialize with HELLO and revocation, including on reused TLS connections.
		if err := lockSessionAdmission(ctx, tx, id); err != nil {
			return err
		}
		var active bool
		err := tx.QueryRow(ctx, `SELECT dispatch_enabled AND revoked_at IS NULL AND NOT EXISTS (
			SELECT 1 FROM worker_certificate_denylist WHERE issuer_sha256=$2 AND serial_decimal=$3)
			FROM worker_identities WHERE worker_id=$1 FOR SHARE`, id, issuer, serial).Scan(&active)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRenewalDenied
		}
		if err != nil {
			return err
		}
		if !active || !time.Now().Before(leaf.NotAfter) {
			return ErrRenewalDenied
		}

		// A lost response can be retried with the same pending key. Never
		// issue a second successor, even if the CSR signature changes.
		err = tx.QueryRow(ctx, `SELECT certificate_der FROM worker_certificate_renewals
			WHERE worker_id=$1 AND issuer_sha256=$2 AND previous_serial=$3`, id, issuer, serial).Scan(&der)
		fresh := errors.Is(err, pgx.ErrNoRows)
		if fresh {
			req.PeerDER = leaf.Raw
			cert, err := ExchangeRenewal(ctx, h.renewalTransport, "http://issuer", req)
			if err != nil {
				return err
			}
			block, rest := pem.Decode(cert)
			if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
				return errors.New("invalid issuer response")
			}
			der = block.Bytes
		} else if err != nil {
			return err
		}
		next, err := x509.ParseCertificate(der)
		if err != nil {
			return err
		}
		nextID, err := workerIDFromLeaf(next)
		if err != nil || nextID != id || issuerSHA256(next) != issuer || next.Subject.CommonName != leaf.Subject.CommonName ||
			!key.Equal(next.PublicKey) || next.IsCA || !next.NotAfter.After(leaf.NotAfter) {
			return ErrRenewalDenied
		}
		if !fresh {
			return nil
		}
		_, err = tx.Exec(ctx, `INSERT INTO worker_certificate_renewals
			(worker_id,issuer_sha256,previous_serial,next_serial,certificate_der,initial_serial)
			VALUES($1,$2,$3,$4,$5,COALESCE((SELECT initial_serial FROM worker_certificate_renewals
				WHERE worker_id=$1 AND issuer_sha256=$2 AND next_serial=$3),$3))`,
			id, issuer, serial, next.SerialNumber.String(), der)
		return err
	})
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}
