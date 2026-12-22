package workerpreview

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/tileforge/octoconv/workerpreview/spec"
	"golang.org/x/image/webp"
)

type fake struct {
	calls int
	fail  bool
}

func (f *fake) Convert(_ context.Context, _, path string, _ map[string]any) error {
	f.calls++
	if f.fail {
		return errors.New("no frame")
	}
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	image := image.NewNRGBA(image.Rect(0, 0, 320, 160))
	for y := 0; y < 160; y++ {
		for x := 0; x < 320; x++ {
			image.Set(x, y, color.NRGBA{255, 0, 0, 255})
		}
	}
	return png.Encode(out, image)
}
func TestVariants(t *testing.T) {
	for _, format := range []string{"png", "webp"} {
		w := New([]byte(`{"enabled":true,"sizes":[128,512,1280],"format":"` + format + `","links":["a","b","c"]}`))
		f := new(fake)
		dir := t.TempDir()
		w.Generate(t.Context(), filepath.Join(dir, "in.ext"), f)
		files, _ := os.ReadDir(dir)
		if f.calls != 1 || len(files) != 0 {
			t.Fatal(f.calls, files)
		}
		puts := 0
		ext := w.Upload(t.Context(), func(_ context.Context, url string, data []byte, mime string) error {
			puts++
			if mime != "image/"+format {
				t.Fatal(mime)
			}
			if url == "b" {
				return errors.New("unavailable")
			}
			decoder := png.Decode
			if format == "webp" {
				decoder = webp.Decode
			}
			pic, err := decoder(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			b := pic.Bounds()
			if b.Dx() != w.plan.Sizes[puts-1] || b.Dx() != b.Dy() {
				t.Fatal(b)
			}
			if _, g, _, _ := pic.At(0, 0).RGBA(); g == 0 {
				t.Fatal("missing padding")
			}
			return nil
		})
		r, ok := ext["previews"].([]spec.Receipt)
		if !ok || len(r) != 2 || r[0].Ordinal != 1 || r[1].Ordinal != 3 || len(r[1].SHA256) != 64 {
			t.Fatal(ext)
		}
	}
}
