package workerproto

import (
	"context"
	"fmt"
	"strings"

	"github.com/tileforge/octoconv/internal/convert"
)

// PreviewEngine lists protocol-only render pairs. A source has exactly one
// owner even when several engines can rasterize it. CAD retains its existing
// registry entries and versioned option handling.
func PreviewEngine(operation, source, target string) string {
	if operation != convert.OperationRender || target != "png" {
		return ""
	}
	switch source {
	case "png", "jpg", "webp", "heic", "tiff":
		return convert.EngineImage
	case "mp4", "mov", "avi", "mkv", "webm":
		return convert.EngineAV
	case "docx", "odt", "xlsx", "ods", "pptx", "odp":
		return convert.EngineDocument
	case "html":
		return convert.EngineHTML
	case "pdf":
		return convert.EngineOCR
	case "md", "rst", "org", "epub":
		return convert.EnginePandoc
	case "latex":
		return convert.EngineTectonic
	}
	return ""
}

// MatchesPreview checks the approved capability, not just its accounting key.
func (m Match) MatchesPreview(engine string) bool {
	return engine != "" && m.ClientOperation == convert.OperationRender && m.LegacyOperation == convert.OperationRender &&
		m.LegacyEngine == engine && m.CapabilityVersion == 1 && m.CapabilityID == "octoconv.render."+engine
}

// PreviewFormats resolves the optional roles in one query. A disabled,
// paused or revoked identity must disappear without restarting the API.
func (r *Repo) PreviewFormats(ctx context.Context) (map[string][]convert.Pair, error) {
	rows, err := r.pool.Query(ctx, `
 SELECT c.id,c.version,c.client_operation,c.legacy_operation,c.legacy_engine,
        f.source_format,f.target_format
 FROM worker_capability_formats f
 JOIN worker_capabilities c ON c.id=f.capability_id AND c.version=f.capability_version
 JOIN worker_identities i ON i.worker_id=c.worker_id
 WHERE f.client_operation='render' AND c.legacy_operation='render' AND c.legacy_engine IS NOT NULL
   AND i.revoked_at IS NULL AND i.dispatch_enabled AND NOT i.operator_paused AND NOT i.installer_paused
 ORDER BY f.source_format`)
	if err != nil {
		return nil, fmt.Errorf("list preview formats: %w", err)
	}
	defer rows.Close()
	pairs := map[string][]convert.Pair{}
	for rows.Next() {
		var m Match
		var pair convert.Pair
		if err := rows.Scan(&m.CapabilityID, &m.CapabilityVersion, &m.ClientOperation, &m.LegacyOperation, &m.LegacyEngine,
			&pair.From, &pair.To); err != nil {
			return nil, fmt.Errorf("read preview format: %w", err)
		}
		engine := PreviewEngine(m.ClientOperation, pair.From, pair.To)
		if m.MatchesPreview(engine) {
			pairs[engine] = append(pairs[engine], pair)
		}
	}
	return pairs, rows.Err()
}

// Reserve these v1 IDs for the corresponding preview operation. A replacement
// approval must not repurpose the same job pin for a conversion.
func previewCapability(id string) bool {
	engine, ok := strings.CutPrefix(id, "octoconv.render.")
	if !ok {
		return false
	}
	switch engine {
	case convert.EngineImage, convert.EngineAV, convert.EngineDocument, convert.EngineHTML, convert.EngineOCR, convert.EnginePandoc, convert.EngineTectonic:
		return true
	}
	return false
}
