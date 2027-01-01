//go:build integration

package workerproto

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/convert"
)

func TestClientQuotaCutover(t *testing.T) {
	ctx := t.Context()
	pool := testPool(t)
	id := insertClient(t, pool)
	setMaxConcurrent(t, pool, id, 0)
	h := &Handler{}
	claim, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer claim.Rollback(ctx)
	if capped, err := h.clientAtCap(ctx, claim, id, convert.EngineImage, uuid.New()); err != nil || capped {
		t.Fatalf("observe mode: capped=%v err=%v", capped, err)
	}
	// A successful decision holds a shared client lock until the worker
	// commits the assignment. A concurrent save must wait for that commit.
	_, err = pool.Exec(ctx, "SELECT id FROM clients WHERE id=$1 FOR UPDATE NOWAIT", id)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("save did not wait for assignment: %v", err)
	}
	if err := claim.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	repo := clients.NewRepo(pool)
	cfg, err := repo.ClientLimits(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Mode = "enforce"
	if err := repo.SaveClientLimits(ctx, id, cfg); err != nil {
		t.Fatal(err)
	}
	next, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Rollback(ctx)
	if capped, err := h.clientAtCap(ctx, next, id, convert.EngineImage, uuid.New()); err != nil || !capped {
		t.Fatalf("enforce mode: capped=%v err=%v", capped, err)
	}
}
