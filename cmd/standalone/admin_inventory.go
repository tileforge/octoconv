package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/enrollment"
)

var grantName = regexp.MustCompile(`^[0-9a-f]{64}\.json$`)
var serialNumber = regexp.MustCompile(`^[1-9][0-9]{0,39}$`)

type archivedLeaf struct {
	id   uuid.UUID
	cert *x509.Certificate
}

func (s issuer) archived(roots []byte, serial string) (archivedLeaf, error) {
	if !serialNumber.MatchString(serial) {
		return archivedLeaf{}, errDenied
	}
	data, err := os.ReadFile(filepath.Join(s.grants, serial+".crt"))
	if err != nil {
		return archivedLeaf{}, errDenied
	}
	id, cert, err := revocationTarget(data, roots)
	if err != nil || cert.SerialNumber.String() != serial {
		return archivedLeaf{}, errDenied
	}
	return archivedLeaf{id, cert}, nil
}

func (s issuer) walkGrants(ctx context.Context, visit func(string) error) error {
	dir, err := os.Open(s.grants)
	if err != nil {
		return err
	}
	defer dir.Close()
	for {
		files, err := dir.ReadDir(128)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		for _, file := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			if file.Type().IsRegular() {
				if err := visit(file.Name()); err != nil {
					return err
				}
			}
		}
	}
}

func (s issuer) inventory(ctx context.Context, view *enrollment.Inventory, roots []byte, now time.Time) error {
	err := s.walkGrants(ctx, func(name string) error {
		switch {
		case grantName.MatchString(name):
			data, err := os.ReadFile(filepath.Join(s.grants, name))
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			var g grant
			if json.Unmarshal(data, &g) == nil && g.ID == view.ID && g.Role == view.Role && now.Before(g.Expires) {
				view.Pending = append(view.Pending, enrollment.Pending{Reference: fingerprint([]byte(name)), Expires: g.Expires})
			}
		case strings.HasSuffix(name, ".crt"):
			leaf, err := s.archived(roots, strings.TrimSuffix(name, ".crt"))
			if err != nil {
				return err
			}
			if leaf.id == view.ID && now.Before(leaf.cert.NotAfter) {
				view.Certificates = append(view.Certificates, enrollment.Certificate{Serial: leaf.cert.SerialNumber.String(), Expires: leaf.cert.NotAfter})
			}
		}
		if len(view.Pending)+len(view.Certificates) > 4000 {
			return errors.New("inventory too large")
		}
		return nil
	})
	sort.Slice(view.Pending, func(i, j int) bool { return view.Pending[i].Expires.Before(view.Pending[j].Expires) })
	sort.Slice(view.Certificates, func(i, j int) bool { return view.Certificates[i].Expires.After(view.Certificates[j].Expires) })
	return err
}

// Consume under the same lock as redemption. At most one may succeed.
func (s issuer) cancelInvitation(ctx context.Context, id uuid.UUID, ref string, now time.Time) error {
	found := errors.New("consumed")
	err := s.walkGrants(ctx, func(name string) error {
		if !grantName.MatchString(name) || fingerprint([]byte(name)) != ref {
			return nil
		}
		path := filepath.Join(s.grants, name)
		data, err := os.ReadFile(path)
		var g grant
		if err != nil || json.Unmarshal(data, &g) != nil || g.ID != id || !now.Before(g.Expires) {
			return errDenied
		}
		if err := s.consume(path, data); err != nil {
			return err
		}
		return found
	})
	if err == found {
		return nil
	}
	if err == nil {
		return errDenied
	}
	return err
}
