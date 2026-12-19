package workerproto

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
)

func (m *memStore) Upload(_ context.Context, key string, r io.Reader, _ int64, _ string) error {
	data, err := io.ReadAll(r)
	if err == nil {
		m.put(key, data)
	}
	return err
}

func previewPNG(t *testing.T, w, h int) []byte {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCADPreviewLimits(t *testing.T) {
	good := previewPNG(t, 512, 512)
	if previewSize(good) != 512 {
		t.Fatal("valid draft rejected")
	}
	for _, data := range [][]byte{good[:len(good)-8], append(good, 1), []byte("bad"), make([]byte, maxPreviewBytes+1), previewPNG(t, 512, 256), previewPNG(t, 513, 513), previewPNG(t, 255, 255)} {
		if previewSize(data) != 0 {
			t.Fatal("invalid draft accepted")
		}
	}
}

func TestCADPreviewProtocol(t *testing.T) {
	ln := startWorkerListener(t)
	live := ln.hello(t, readPositiveFixture(t, "manifest-cad-render.json"))
	id, a := claimCADRender(t, live, "step")
	attempt := uuid.MustParse(a.AttemptID)
	path := strings.TrimSuffix(attemptPaths(live.addr, attempt)[1], "/progress") + "/preview"
	send := func(data []byte, token string, want int) {
		t.Helper()
		raw, err := json.Marshal(previewRequest{ProtocolVersion: "2", PNG: data})
		if err != nil {
			t.Fatal(err)
		}
		if code, _, resp := postAttempt(t, live, path, token, raw); code != want {
			t.Fatalf("preview HTTP %d, want %d: %s", code, want, resp)
		}
	}
	data := previewPNG(t, 256, 256)
	send(data, a.AttemptToken, http.StatusForbidden)
	ctx := t.Context()
	if _, err := live.pool.Exec(ctx, `UPDATE jobs SET options='{"progressive":true}' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	send(data, strings.Repeat("0", 64), http.StatusForbidden)
	send([]byte("bad"), a.AttemptToken, http.StatusBadRequest)
	send(data, a.AttemptToken, http.StatusOK)
	send(data, a.AttemptToken, http.StatusForbidden)
	repo := jobs.NewRepo(live.pool)
	j, err := repo.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	p, err := repo.CurrentCADPreview(ctx, id, j.ClientID, j.Attempts)
	if err != nil || p == nil || p.AttemptID != attempt || p.Size != 256 {
		t.Fatalf("draft %+v, err %v", p, err)
	}
	if p, err := repo.CurrentCADPreview(ctx, id, uuid.New(), j.Attempts); err != nil || p != nil {
		t.Fatal("cross-client draft")
	}
	if p, err := repo.CurrentCADPreview(ctx, id, j.ClientID, j.Attempts+1); err != nil || p != nil {
		t.Fatal("cross-attempt draft")
	}
	if out, err := repo.Outputs(ctx, id); err != nil || len(out) != 0 {
		t.Fatal("draft became a job output")
	}
	key := storage.CADPreviewKey(attempt)
	if stored, ok := live.store.get(key); !ok || !bytes.Equal(stored, data) {
		t.Fatal("wrong object")
	}
	if _, err := live.pool.Exec(ctx, `UPDATE worker_slot_holds SET lease_expires_at=now()-interval '1 second' WHERE id=$1`, attempt); err != nil {
		t.Fatal(err)
	}
	if p, err := repo.CurrentCADPreview(ctx, id, j.ClientID, j.Attempts); err != nil || p != nil {
		t.Fatal("inactive attempt visible")
	}
	send(data, a.AttemptToken, http.StatusConflict)
	if _, err := live.pool.Exec(ctx, `UPDATE cad_preview_drafts SET expires_at=now()-interval '1 second' WHERE attempt_id=$1`, attempt); err != nil {
		t.Fatal(err)
	}
	live.store.setRemoveErr(errors.New("temporary object store error"))
	if err := sweepCADPreviews(ctx, live.pool, live.store); err != nil {
		t.Fatal(err)
	}
	live.store.setRemoveErr(nil)
	if err := sweepCADPreviews(ctx, live.pool, live.store); err != nil {
		t.Fatal(err)
	}
	if _, ok := live.store.get(key); ok {
		t.Fatal("expired draft left in storage")
	}
}
