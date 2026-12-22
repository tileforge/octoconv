package workerproto

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
	"github.com/tileforge/octoconv/workerpreview/spec"
)

func (h *Handler) previewLinks(ctx context.Context, id uuid.UUID, raw []byte, ttl time.Duration) map[string]any {
	var plan spec.Plan
	if len(raw) == 0 || json.Unmarshal(raw, &plan.Options) != nil || !plan.Enabled || !plan.Valid() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for _, v := range plan.Variants() {
		href, err := h.store.PresignPut(ctx, storage.AttemptOutputKey(id, v.Ordinal), ttl)
		if err != nil {
			return nil
		}
		plan.Links = append(plan.Links, href)
	}
	return map[string]any{"preview": plan}
}

// Preview receipts are optional. The stored request determines all output
// roles, dimensions and keys, including on a retried completion.
func (h *Handler) previewCopies(ctx context.Context, job, attempt uuid.UUID, plan spec.Options, raw json.RawMessage) []jobs.Output {
	var ext struct {
		Previews []spec.Receipt `json:"previews"`
	}
	uploader, ok := h.store.(previewUploader)
	if !ok || len(raw) == 0 || len(raw) > 4096 || json.Unmarshal(raw, &ext) != nil {
		return nil
	}
	variants := plan.Variants()
	if len(ext.Previews) > len(variants) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	seen := map[int]bool{}
	var outputs []jobs.Output
	for _, receipt := range ext.Previews {
		n := receipt.Ordinal
		if n < 1 || n > len(variants) || seen[n] || receipt.ByteSize <= 0 || receipt.ByteSize > spec.MaxBytes || !hex64.MatchString(receipt.SHA256) {
			continue
		}
		seen[n] = true
		v := variants[n-1]
		data := h.previewBytes(ctx, attempt, v, receipt)
		if data == nil {
			continue
		}
		key := storage.AcceptedOutputKey(job, attempt, n, receipt.SHA256)
		mime := "image/" + v.Format
		if err := uploader.Upload(ctx, key, bytes.NewReader(data), int64(len(data)), mime); err != nil {
			continue
		}
		name := v.Role
		if v.Animated {
			name = "motion"
		}
		outputs = append(outputs, jobs.Output{ObjectKey: key, Ordinal: n, Role: v.Role, Format: v.Format, ContentType: mime,
			SizeBytes: int64(len(data)), Filename: fmt.Sprintf("%s-%d.%s", name, v.Size, v.Format)})
	}
	return outputs
}

func (h *Handler) previewBytes(ctx context.Context, attempt uuid.UUID, v spec.Variant, r spec.Receipt) []byte {
	rc, err := h.store.Download(ctx, storage.AttemptOutputKey(attempt, v.Ordinal))
	if err != nil {
		return nil
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, int64(r.ByteSize)+1))
	if err != nil || len(data) != r.ByteSize {
		return nil
	}
	hash := sha256.Sum256(data)
	if hex.EncodeToString(hash[:]) != r.SHA256 || !validPreview(data, v) {
		return nil
	}
	return data
}
