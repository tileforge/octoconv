//go:build integration

package clients_test

import (
	"errors"
	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/clients"
	"testing"
)

func TestAntivirusPolicy(t *testing.T) {
	repo := newTestRepo(t)
	id, err := repo.Create(t.Context(), "scan-"+uuid.NewString(), uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if initial, err := repo.ScanMode(t.Context(), id); err != nil || initial != clients.ScanDisabled {
		t.Fatalf("mode %q: %v", initial, err)
	}
	if err = repo.SetScanMode(t.Context(), id, "disabled", "required"); err != nil {
		t.Fatal(err)
	}
	if err = repo.SetScanMode(t.Context(), id, "disabled", "optional"); !errors.Is(err, clients.ErrScanModeChanged) {
		t.Fatal(err)
	}
	if mode, err := repo.ScanMode(t.Context(), id); err != nil || mode != clients.ScanRequired {
		t.Fatalf("mode %q: %v", mode, err)
	}
}
