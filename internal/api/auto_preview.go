package api

import (
	"encoding/json"
	"net/http"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/workerproto"
	"github.com/tileforge/octoconv/workerpreview/spec"
)

func requestedPreview(r *http.Request) (spec.Options, error) {
	if r.MultipartForm != nil && len(r.MultipartForm.File["preview"]) > 0 {
		return spec.Options{}, spec.ErrOptions
	}
	values := r.Form["preview"]
	if len(values) == 0 {
		return spec.Options{}, nil
	}
	if len(values) != 1 || values[0] == "" {
		return spec.Options{}, spec.ErrOptions
	}
	return spec.Parse([]byte(values[0]))
}

// Use the converter's own renderer and sandbox. No second queue or quota.
func supportsPreview(engine, source, operation string, animated bool) bool {
	if operation != convert.OperationConvert {
		return false
	}
	if animated && engine != convert.EngineAV {
		return false
	}
	switch engine {
	case convert.EngineCAD:
		owner, ok := convert.Default.EngineForOp(convert.OperationRender, source, "png")
		return ok && owner == engine
	case convert.EnginePandoc:
		switch source {
		case "docx", "html", "latex":
			return true
		}
	case convert.EngineDocument:
		if source == "pdf" {
			// The DocParse worker renders the first page of its own source.
			return true
		}
	case convert.EngineOCR:
		if source == "png" || source == "jpg" || source == "tiff" || source == "webp" {
			return true
		}
	}
	return engine != "" && workerproto.PreviewEngine(convert.OperationRender, source, "png") == engine
}

func previewMetadata(item map[string]any, output jobs.Output, raw []byte) {
	if output.Role != jobs.OutputRolePreview && output.Role != jobs.OutputRoleThumbnail {
		return
	}
	var o spec.Options
	if json.Unmarshal(raw, &o) != nil {
		return
	}
	for _, v := range o.Variants() {
		if v.Ordinal == output.Ordinal && v.Role == output.Role && v.Format == output.Format {
			item["width"], item["height"], item["animated"] = v.Size, v.Size, v.Animated
			return
		}
	}
}
