//go:build integration

package main

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/db"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestPackageHoldIsolation(t *testing.T) {
	ctx := t.Context()
	pool, err := db.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	ids := []uuid.UUID{uuid.New(), uuid.New(), uuid.New(), uuid.New()}
	for _, id := range ids {
		if _, err := pool.Exec(ctx, `INSERT INTO worker_identities(worker_id,manifest_sha256,manifest_bytes)
			VALUES($1,repeat('a',64),'x')`, id); err != nil {
			t.Fatal(err)
		}
	}
	defer pool.Exec(ctx, "DELETE FROM worker_identities WHERE worker_id=ANY($1)", ids)
	holdID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO worker_slot_holds(id,owner_key,session_id,lease_expires_at,state)
		VALUES($1,$2,gen_random_uuid(),now()+interval '1 minute','active')`, holdID, ids[3].String()); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, "DELETE FROM worker_slot_holds WHERE id=$1", holdID)
	if err := switchPackage(ctx, pool, ids, false); !errors.Is(err, errPackageBusy) {
		t.Fatalf("expected occupied package: %v", err)
	}
	check := func(held, paused, revoked int) {
		t.Helper()
		var a, b, c int
		if err := pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE installer_paused),count(*) FILTER(WHERE operator_paused),
			count(*) FILTER(WHERE revoked_at IS NOT NULL) FROM worker_identities WHERE worker_id=ANY($1)`, ids).Scan(&a, &b, &c); err != nil {
			t.Fatal(err)
		}
		if a != held || b != paused || c != revoked {
			t.Fatalf("unexpected holds/pauses/revocations: %d %d %d", a, b, c)
		}
	}
	check(0, 0, 0)
	if _, err := pool.Exec(ctx, "UPDATE worker_slot_holds SET state='stopped',released_at=now() WHERE id=$1", holdID); err != nil {
		t.Fatal(err)
	}
	if err := switchPackage(ctx, pool, ids, false); err != nil {
		t.Fatal(err)
	}
	repo := workerproto.NewRepo(pool)
	if err := repo.SetDispatch(ctx, ids[0], false); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetDispatch(ctx, ids[0], true); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetWorkerPaused(ctx, ids[1], true); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE worker_identities SET revoked_at=now() WHERE worker_id=$1", ids[2]); err != nil {
		t.Fatal(err)
	}
	check(4, 1, 1)
	if err := switchPackage(ctx, pool, ids, true); err != nil {
		t.Fatal(err)
	}
	check(0, 1, 1)
	if err := switchPackage(ctx, pool, ids, false); err == nil {
		t.Fatal("accepted revoked package")
	}
	check(0, 1, 1)
}
