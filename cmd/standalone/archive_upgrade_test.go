package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestArchiveManifestUpgrade(t *testing.T) {
	workers, err := selected("")
	if err != nil || len(workers) != 1 || workers[0].role != "archive" {
		t.Fatal("missing default archive role", err)
	}
	w := workers[0]
	previous := read(t, ".", "archive-zip-pack-v1.json")
	if got := fmt.Sprintf("%x", sha256.Sum256(previous)); got != "d6928164f82c6c5a1ac9b932d9f0371d70fad7cdd2f6279937a4c18fbac9fb38" {
		t.Fatalf("unexpected original archive approval %s", got)
	}
	root, owner, now := installation(t)
	if err := owner.provision(root, workers, now, true); err != nil {
		t.Fatal(err)
	}
	core := filepath.Join(root, "core")
	id, current, err := approvedFiles(core, w)
	if err != nil || !bytes.Contains(current, []byte("\"archive_extraction\"")) {
		t.Fatal("fresh installation did not select both modes", err)
	}
	expected := read(t, "..", "..", "docs", "worker-protocol", "examples", "positive", w.file)
	if !bytes.Equal(current, expected) {
		t.Fatal("installed ZIP approval differs from the tested assignment contract")
	}
	for _, p := range []string{filepath.Join(core, "manifests", id.String(), "manifest.json"), filepath.Join(root, w.role, "manifest.json")} {
		if err := write(p, previous, 0444, -1); err != nil {
			t.Fatal(err)
		}
	}
	for _, create := range []bool{true, false} {
		if err := owner.provision(root, workers, now, create); err != nil {
			t.Fatal(err)
		}
		uuidAfter, got, err := approvedFiles(core, w)
		if err != nil || uuidAfter != id || !bytes.Equal(got, previous) || !bytes.Equal(read(t, root, w.role, "manifest.json"), previous) {
			t.Fatalf("provision(create=%t) changed the approved archive identity", create)
		}
	}
	if _, err := trustedManifest(w, append(bytes.Clone(previous), ' ')); err == nil {
		t.Fatal("accepted altered legacy bytes")
	}
	for _, other := range catalog {
		if other.role == w.role {
			continue
		}
		if _, err := trustedManifest(other, previous); err == nil {
			t.Fatalf("accepted archive approval for %s", other.role)
		}
	}
}

func TestArchivePendingManifestUpgrade(t *testing.T) {
	root, owner, now := installation(t)
	workers, err := selected("")
	if err != nil {
		t.Fatal(err)
	}
	// First provisioning stopped after persisting the Core copy.
	id := uuid.NewString()
	if err := write(filepath.Join(root, "authority", "archive.id.pending"), []byte(id), 0600, -1); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "core", "manifests", id)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	previous := read(t, ".", "archive-zip-pack-v1.json")
	if err := write(filepath.Join(dir, "manifest.json"), previous, 0444, -1); err != nil {
		t.Fatal(err)
	}
	if err := owner.provision(root, workers, now, true); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(t, root, "archive", "manifest.json"), previous) || string(read(t, root, "authority", "archive.id")) != id {
		t.Fatal("replaced pending archive approval")
	}
}
