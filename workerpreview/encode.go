package workerpreview

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"

	"github.com/HugoSmits86/nativewebp"
	"github.com/tileforge/octoconv/workerpreview/spec"
	"golang.org/x/image/draw"
)

func temporary(input, suffix string) (string, error) {
	file, err := os.CreateTemp(filepath.Dir(input), ".preview-*."+suffix)
	if err != nil {
		return "", err
	}
	name := file.Name()
	if err := file.Close(); err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

func readPreview(name string, limit int64) ([]byte, error) {
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > limit {
		return nil, errors.New("invalid preview output")
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit+1))
}

func renderPNG(ctx context.Context, input string, r Renderer) (image.Image, error) {
	out, err := temporary(input, "png")
	if err != nil {
		return nil, err
	}
	defer os.Remove(out)
	if err := r.Convert(ctx, input, out, nil); err != nil {
		return nil, err
	}
	raw, err := readPreview(out, 24<<20)
	if err != nil {
		return nil, err
	}
	config, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || config.Width > 2048 || config.Height > 2048 {
		return nil, errors.New("unexpected poster dimensions")
	}
	return png.Decode(bytes.NewReader(raw))
}

func renderClip(ctx context.Context, input string, r clipRenderer) ([]byte, error) {
	out, err := temporary(input, "webp")
	if err != nil {
		return nil, err
	}
	defer os.Remove(out)
	if err := r.RenderClip(ctx, input, out, spec.MotionEdge); err != nil {
		return nil, err
	}
	return readPreview(out, spec.MaxBytes)
}

func resize(src image.Image, edge int, format string) ([]byte, error) {
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, edge, edge))
	w, h := b.Dx(), b.Dy()
	longest := max(w, h)
	w, h = max(1, w*edge/longest), max(1, h*edge/longest)
	if w != h {
		draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	}
	box := image.Rect(0, 0, w, h).Add(image.Pt((edge-w)/2, (edge-h)/2))
	draw.CatmullRom.Scale(dst, box, src, b, draw.Src, nil)
	var buf bytes.Buffer
	var err error
	if format == "png" {
		err = png.Encode(&buf, dst)
	} else {
		err = nativewebp.Encode(&buf, dst, &nativewebp.Options{CompressionLevel: nativewebp.BestSpeed})
	}
	return buf.Bytes(), err
}
