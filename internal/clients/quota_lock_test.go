//go:build integration

package clients_test

import (
	"context"
	"testing"
	"time"

	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/db"
)

// Reproduce the first insert on both connections. A writer that touches the
// unique index before waiting on the parent will deadlock the form save.
func TestFirstQuotaInsertWaitsForClient(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cli := newTestRepo(t)
	id := newLimitsTestClient(t, cli)
	pool, err := db.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, "SELECT id FROM clients WHERE id=$1 FOR UPDATE", id); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- cli.SetLimit(ctx, id, clients.Limit{Engine: "image", MaxConcurrent: intPtr(3)})
	}()
	for {
		var waiting bool
		err = tx.QueryRow(ctx, `SELECT EXISTS (
   SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("CLI returned before client lock release: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO client_limits(client_id,engine,max_concurrent)
   VALUES($1,'image',1)`, id); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	row, err := cli.GetLimit(ctx, id, "image")
	if err != nil || row == nil || row.MaxConcurrent == nil || *row.MaxConcurrent != 3 {
		t.Fatal("CLI update was lost")
	}
}
