package api

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"

	"github.com/HugoSmits86/nativewebp"
	"github.com/google/uuid"
	"golang.org/x/image/draw"
)

var errPreviewImage = errors.New("invalid preview image")

// Limit large decode, scaling and WebP buffers independently of job waits.
var previewEncoders = make(chan struct{}, 2)

// Only process a worker's primary PNG. Original files always go through
// worker admission and the renderer's sandbox.
func (s *Server) previewImage(ctx context.Context, store repeatStorage, id uuid.UUID, v previewVariant) ([]byte, error) {
	select {
	case previewEncoders <- struct{}{}:
		defer func() { <-previewEncoders }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	const maxPNG = 24 << 20
	out, err := s.primaryOutput(ctx, id)
	if err != nil && !errors.Is(err, errNoPrimary) {
		return nil, err
	}
	if out.Format != "png" || out.SizeBytes <= 0 || out.SizeBytes > maxPNG {
		return nil, errPreviewImage
	}
	body, err := store.Download(ctx, out.ObjectKey)
	if err != nil {
		if found, probeErr := store.ObjectExists(ctx, out.ObjectKey); probeErr == nil && !found {
			return nil, errPreviewImage
		}
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, out.SizeBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != out.SizeBytes {
		return nil, errPreviewImage
	}
	return encodePreview(ctx, data, v)
}

func encodePreview(ctx context.Context, data []byte, v previewVariant) ([]byte, error) {
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width < 1 || config.Width > 2048 || config.Height < 1 || config.Height > 2048 {
		return nil, errPreviewImage
	}
	h := max(1, (v.width*config.Height+config.Width/2)/config.Width)
	if h > 2048 {
		return nil, errors.New("preview exceeds height limit")
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	src, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errPreviewImage
	}
	if config.Width != v.width {
		dst := image.NewNRGBA(image.Rect(0, 0, v.width, h))
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
		src = dst
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var buf bytes.Buffer
	if v.format == "webp" {
		err = nativewebp.Encode(&buf, src, &nativewebp.Options{CompressionLevel: nativewebp.BestSpeed})
	} else if config.Width == v.width {
		return data, nil
	} else {
		err = png.Encode(&buf, src)
	}
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
