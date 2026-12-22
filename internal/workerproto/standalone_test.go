//go:build integration

package workerproto

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
	if err != nil || len(files) != 22 {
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
	pairs, err := repo.PreviewFormats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"image": 5, "av": 5, "document": 6, "html": 1, "ocr": 1, "pandoc": 4, "tectonic": 1}
	if len(pairs) != len(want) {
		t.Fatalf("unexpected preview engines %v", pairs)
	}
	for engine, n := range want {
		if len(pairs[engine]) != n {
			t.Errorf("%s preview pairs %v, want %d", engine, pairs[engine], n)
		}
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM worker_identities").Scan(&count); err != nil || count != len(files) {
		t.Fatalf("identities after conflicts = %d, %v", count, err)
	}
}

func TestStandaloneRevocation(t *testing.T) {
	ctx := t.Context()
	ln := startWorkerListener(t)
	session := ln.hello(t, archiveClaimManifest(t))
	id := session.workerID
	if err := ln.repo.RevokeWorker(ctx, uuid.New()); !errors.Is(err, ErrWorkerNotFound) {
		t.Fatalf("unknown worker: %v", err)
	}
	for range 2 {
		if err := ln.repo.RevokeWorker(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	var closed bool
	if err := ln.pool.QueryRow(ctx, "SELECT closed_at IS NOT NULL FROM worker_sessions WHERE id=$1", session.sessionID).Scan(&closed); err != nil || !closed {
		t.Fatalf("session still live: %v", err)
	}
	if err := ln.repo.ApproveInitial(ctx, id, session.manifest); err != nil {
		t.Fatal(err)
	}
	if ok, err := ln.repo.identityExists(ctx, id); err != nil || ok {
		t.Fatalf("worker trusted after bootstrap: %v", err)
	}
	if _, ok, err := ln.repo.Lookup(ctx, "archive", "files", "zip"); err != nil || ok {
		t.Fatalf("revoked capability still routed: %v", err)
	}
	if err := ln.repo.openSession(ctx, newSession{ID: uuid.New(), WorkerID: id, TokenHash: strings.Repeat("a", 64), ManifestSHA: manifestDigest(session.manifest), Serial: "55", IssuerSHA: strings.Repeat("a", 64), FreeSlots: 1}); !errors.Is(err, ErrWorkerNotFound) {
		t.Fatalf("late HELLO: %v", err)
	}
}

func TestRevokeDuringPull(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ln := startWorkerListener(t)
	live := ln.hello(t, archiveClaimManifest(t))
	// Hold the first row lock that a real pull takes.
	tx, err := ln.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT FROM worker_sessions WHERE id=$1 FOR UPDATE`, live.sessionID); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- ln.repo.RevokeWorker(ctx, live.workerID) }()
	// Observe that the revoker is waiting for this session, then take the
	// identity row immediately. The revoker cannot hold it yet.
	for {
		var waiting bool
		if err = ln.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
        WHERE $1::int = ANY(pg_blocking_pids(pid)))`, int(tx.Conn().PgConn().PID())).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err = tx.Exec(ctx, `SELECT FROM worker_identities WHERE worker_id=$1 FOR UPDATE NOWAIT`, live.workerID); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-result; err != nil {
		t.Fatal(err)
	}
}

func TestRevokedHelloOnExistingTLS(t *testing.T) {
	ln := startWorkerListener(t)
	manifest := archiveClaimManifest(t)
	live := ln.hello(t, manifest)
	pair := mintClientCert(t, ln.ca, ln.caKey, live.workerID)
	conn := dialWorkerTLS(t, ln.addr, ln.ca, pair, "worker.octoconv.local")
	defer conn.Close()
	client := &rawHTTP{t: t, conn: conn, reader: bufio.NewReader(conn)}
	body := helloBody(live.workerID, manifestDigest(manifest), 1)
	if status, _, _ := client.exchange(http.MethodPost, "/worker/v1/sessions", "", body, nil); status != 200 {
		t.Fatalf("initial hello: %d", status)
	}
	if err := ln.repo.RevokeWorker(t.Context(), live.workerID); err != nil {
		t.Fatal(err)
	}
	status, hdr, resp := client.exchange(http.MethodPost, "/worker/v1/sessions", "", body, nil)
	assertProtocolError(t, status, hdr, resp, http.StatusUnauthorized, "session_closed")
}

func TestProfileDispatchAndReplacement(t *testing.T) {
	ctx := t.Context()
	ln := startWorkerListener(t)
	live := ln.hello(t, archiveClaimManifest(t))
	for _, on := range []bool{false, true} {
		if err := ln.repo.SetDispatch(ctx, live.workerID, on); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := ln.repo.Lookup(ctx, "archive", "files", "zip"); err != nil || ok != on {
			t.Fatalf("dispatch %v: %v %v", on, ok, err)
		}
	}
	var old, issuer string
	if err := ln.pool.QueryRow(ctx, "SELECT cert_serial_decimal,issuer_sha256 FROM worker_sessions WHERE id=$1", live.sessionID).Scan(&old, &issuer); err != nil {
		t.Fatal(err)
	}
	next := newSession{ID: live.sessionID, WorkerID: live.workerID, Serial: "5678", IssuerSHA: issuer, Predecessor: old, TokenHash: strings.Repeat("a", 64), ManifestSHA: manifestDigest(live.manifest)}
	if err := ln.repo.openSession(ctx, next); err == nil {
		t.Fatal("duplicate session ID accepted")
	}
	if denied, err := ln.repo.serialDenied(ctx, issuer, old); err != nil || denied {
		t.Fatal("rejected replacement retired old serial")
	}
	next.ID = uuid.New()
	if err := ln.repo.openSession(ctx, next); err != nil {
		t.Fatal(err)
	}
	if denied, err := ln.repo.serialDenied(ctx, issuer, old); err != nil || !denied {
		t.Fatal("predecessor still trusted")
	}
	var closed bool
	if err := ln.pool.QueryRow(ctx, "SELECT closed_at IS NOT NULL FROM worker_sessions WHERE id=$1", live.sessionID).Scan(&closed); err != nil || !closed {
		t.Fatal("old session still open")
	}
}
