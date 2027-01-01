package workerproto

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

type brokenVerificationStore struct {
	*memStore
	failure string
}

func (s brokenVerificationStore) ObjectSize(ctx context.Context, key string) (int64, error) {
	if s.failure == "size" {
		return 0, io.ErrUnexpectedEOF
	}
	return s.memStore.ObjectSize(ctx, key)
}
func (s brokenVerificationStore) Download(ctx context.Context, key string) (io.ReadCloser, error) {
	switch s.failure {
	case "download":
		return nil, io.ErrUnexpectedEOF
	case "read":
		return io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF)), nil
	}
	return s.memStore.Download(ctx, key)
}
func TestCopyVerificationFailureCleanup(t *testing.T) {
	pool := testPool(t)
	for _, failure := range []string{"size", "download", "read"} {
		t.Run(failure, func(t *testing.T) {
			ctx := t.Context()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			store := brokenVerificationStore{newMemStore(), failure}
			store.objects["src"] = []byte("test")
			h := Handler{store: store}
			_, err = h.copyMatched(ctx, tx, "src", "dst", "render", "step", completeArtifact{Role: "preview", Format: "png"}, 4, 1024)
			var failed *completeFailure
			if !errors.As(err, &failed) || failed.status != 500 || failed.code != "invalid_message" {
				t.Fatalf("changed response: %v", err)
			}
			if _, found := store.objects["dst"]; found || len(store.removes) != 1 || store.removes[0] != "dst" {
				t.Fatal("unpublished copy left in storage")
			}
		})
	}
}
