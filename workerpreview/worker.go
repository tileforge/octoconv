// Package workerpreview produces best-effort previews on a conversion attempt.
package workerpreview

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/tileforge/octoconv/workerpreview/spec"
)

type Renderer interface {
	Convert(context.Context, string, string, map[string]any) error
}

type clipRenderer interface {
	RenderClip(context.Context, string, string, int) error
}

type Work struct {
	plan  spec.Plan
	files [][]byte
}

// New accepts only a valid plan from Core. Existing assignments omit it.
func New(raw json.RawMessage) *Work {
	var plan spec.Plan
	if len(raw) == 0 || json.Unmarshal(raw, &plan) != nil || !plan.Enabled || !plan.Valid() || len(plan.Links) != len(plan.Variants()) {
		return nil
	}
	return &Work{plan: plan, files: make([][]byte, len(plan.Links))}
}

// Leave time for the primary upload, a terminal report and lease renewal.
func budget(ctx context.Context) time.Duration {
	d := 30 * time.Second
	if end, ok := ctx.Deadline(); ok {
		d = min(d, (time.Until(end)-20*time.Second)/3)
	}
	return d
}

// Generate runs while the original input and any attachments are still on disk.
func (w *Work) Generate(ctx context.Context, input string, renderer Renderer) {
	if w == nil || renderer == nil || ctx.Err() != nil || budget(ctx) <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, budget(ctx))
	defer cancel()
	poster, err := renderPNG(ctx, input, renderer)
	if err != nil {
		return
	}
	for i, v := range w.plan.Variants() {
		if ctx.Err() != nil {
			return
		}
		var data []byte
		if v.Animated {
			if av, ok := renderer.(clipRenderer); ok {
				data, err = renderClip(ctx, input, av)
			}
		} else {
			data, err = encodeWithin(ctx, func() ([]byte, error) { return resize(poster, v.Size, v.Format) })
		}
		if err == nil && len(data) > 0 && len(data) <= spec.MaxBytes {
			w.files[i] = data
		}
	}
}

// Upload runs after the main file is staged. Missing variants and failed
// uploads never become receipts and never replace the conversion result.
func (w *Work) Upload(ctx context.Context, put func(context.Context, string, []byte, string) error) map[string]any {
	if w == nil || budget(ctx) <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, min(8*time.Second, budget(ctx)))
	defer cancel()
	var receipts []spec.Receipt
	for i, v := range w.plan.Variants() {
		data := w.files[i]
		if len(data) == 0 || ctx.Err() != nil {
			continue
		}
		if err := put(ctx, w.plan.Links[i], data, "image/"+v.Format); err != nil {
			continue
		}
		hash := sha256.Sum256(data)
		receipts = append(receipts, spec.Receipt{Ordinal: v.Ordinal, SHA256: hex.EncodeToString(hash[:]), ByteSize: len(data)})
	}
	if len(receipts) == 0 {
		return nil
	}
	return map[string]any{"previews": receipts}
}
