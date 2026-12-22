package workerpreview

import (
	"context"
	"errors"
	"image"
)

// Only the renderer's intermediate poster reaches this decoder. The
// original upload has its own engine-specific size and pixel limits.
func posterFits(c image.Config) bool {
	return c.Width > 0 && c.Height > 0 && c.Width <= (2048*2048)/c.Height
}

// Encoders can finish an in-memory operation after the caller times out.
// Bound that work per process, including when a worker takes the next job.
var encoders = make(chan struct{}, 2)

func encodeWithin(ctx context.Context, encode func() ([]byte, error)) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case encoders <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			<-encoders
			if recover() != nil {
				done <- result{err: errors.New("preview encoding failed")}
			}
		}()
		data, err := encode()
		done <- result{data, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case out := <-done:
		return out.data, out.err
	}
}
