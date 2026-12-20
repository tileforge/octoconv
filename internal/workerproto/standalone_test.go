//go:build integration

package workerproto

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Use a disposable test database, just like the listener conformance suite.
func TestStandaloneCatalog(t *testing.T) {
	pool := testPool(t)
	resetWorkerState(t, pool)
	t.Cleanup(func() { resetWorkerState(t, pool) })
	repo := NewRepo(pool)
	ctx := t.Context()
	files, err := filepath.Glob("../../cmd/standalone/manifests/*.json")
	if err != nil || len(files) != 13 {
		t.Fatalf("manifest list: %v, %v", files, err)
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			body, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			id := uuid.New()
			if err := repo.ApproveInitial(ctx, id, body); err != nil {
				t.Fatal(err)
			}
			var first, second time.Time
			row := func(ts *time.Time) []byte {
				t.Helper()
				var installed []byte
				if err := pool.QueryRow(ctx, "SELECT approved_at, manifest_bytes FROM worker_identities WHERE worker_id = $1", id).Scan(ts, &installed); err != nil {
					t.Fatal(err)
				}
				return installed
			}
			row(&first)
			if err := repo.ApproveInitial(ctx, id, body); err != nil {
				t.Fatal(err)
			}
			if err := repo.ApproveInitial(ctx, id, append(bytes.Clone(body), ' ')); err == nil {
				t.Fatal("changed bytes replaced approval")
			}
			if err := repo.ApproveInitial(ctx, uuid.New(), body); err == nil {
				t.Fatal("another identity claimed an approved capability")
			}
			if !bytes.Equal(row(&second), body) || !first.Equal(second) {
				t.Fatal("approval mutated on restart")
			}
		})
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM worker_identities").Scan(&count); err != nil || count != len(files) {
		t.Fatalf("identities after conflicts = %d, %v", count, err)
	}
}
