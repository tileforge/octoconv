package workerpreview

import (
	"context"
	"errors"
	"image"
	"testing"
	"time"
)

func TestIntermediateLimit(t *testing.T) {
	for _, tc := range []struct {
		w, h int
		ok   bool
	}{
		{4096, 1024, true}, {1024, 4096, true}, {2048, 2048, true}, {2048, 2049, false}, {1, 0, false},
	} {
		if posterFits(image.Config{Width: tc.w, Height: tc.h}) != tc.ok {
			t.Fatal(tc)
		}
	}
}

func TestEncodingDoesNotHoldThePrimaryResult(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	_, err := encodeWithin(ctx, func() ([]byte, error) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
		return nil, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatalf("encoding delayed primary: %v", err)
	}
}
