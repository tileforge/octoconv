package workerproto

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tileforge/octoconv/internal/convert"
)

const (
	OptimizeOperation          = "optimize"
	OptimizeAVCapability       = "octoconv.optimize.av"
	OptimizeImageCapability    = "octoconv.optimize.image"
	OptimizeDocumentCapability = "octoconv.optimize.document"
	MaxOptimizeBytes           = 100 << 20
	MaxOptimizeAVBytes         = 2 << 30
)

// IsDataOperation also identifies operations with more than one possible engine.
func IsDataOperation(op string) bool {
	return op == OptimizeOperation || DataEngine(op) != ""
}

// DataRoute binds a data operation to the engine for the actual input.
// A PDF cannot be sent to an image worker, even under a stale catalog.
func DataRoute(op, source, target string) string {
	if !DataPair(op, source, target) {
		return ""
	}
	if op != OptimizeOperation {
		return DataEngine(op)
	}
	switch source {
	case "pdf":
		return convert.EngineDocument
	case "jpg", "png", "webp":
		return convert.EngineImage
	default:
		return convert.EngineAV
	}
}

func (m Match) MatchesDataPair(op, source, target string) bool {
	return m.MatchesData(op) && m.LegacyEngine == DataRoute(op, source, target)
}

func dataFormatCount(op, engine string) int {
	n := 0
	for _, p := range DataPairs(op) {
		if DataRoute(op, p[0], p[1]) == engine {
			n++
		}
	}
	return n
}

// Do not allow a quality slider or stale preset to implicitly enable loss.
func validOptimizeOptions(source string, raw []byte) bool {
	var opts map[string]jsontext.Value
	if jsonv2.Unmarshal(raw, &opts) != nil || opts == nil {
		return false
	}
	mode := "lossless"
	for k, v := range opts {
		switch k {
		case "mode":
			if jsonv2.Unmarshal(v, &mode) != nil || (mode != "lossless" && mode != "lossy") {
				return false
			}
		case "level":
			var level string
			if jsonv2.Unmarshal(v, &level) != nil || (level != "light" && level != "balanced" && level != "strong") {
				return false
			}
		case "quality":
			var q int
			if jsonv2.Unmarshal(v, &q) != nil || q < 1 || q > 100 {
				return false
			}
		default:
			return false
		}
	}
	_, quality := opts["quality"]
	_, level := opts["level"]
	if mode == "lossless" {
		return !quality && !level
	}
	if DataRoute(OptimizeOperation, source, source) == convert.EngineAV {
		return !quality
	}
	return !level && (source == "jpg" || source == "webp" || source == "pdf" && !quality)
}

// OptimizeByteLimit is the maximum source and result size before deployment limits.
func OptimizeByteLimit(format string) int64 {
	switch DataRoute(OptimizeOperation, format, format) {
	case convert.EngineAV:
		return MaxOptimizeAVBytes
	case convert.EngineImage, convert.EngineDocument:
		return MaxOptimizeBytes
	default:
		return 0
	}
}

// SetOptimizeLimits installs the per-format host ceilings before serving pulls.
func (h *Handler) SetOptimizeLimits(limits map[string]int64) {
	h.optimizeLimits = make(map[string]int64)
	for _, pair := range DataPairs(OptimizeOperation) {
		format := pair[0]
		limit := OptimizeByteLimit(format)
		if host, ok := limits[format]; ok {
			limit = min(limit, host)
		}
		h.optimizeLimits[format] = limit
	}
}

// Recheck the single source, approval and live upload cap on the transaction
// already holding the job or attempt. A zero size means the job is ineligible.
func (h *Handler) dataInputBounds(ctx context.Context, tx pgx.Tx, jobID, sessionID uuid.UUID, op, format string) (size, limit int64, err error) {
	target := format
	limit = h.optimizeLimits[format]
	if op == FingerprintOperation {
		target, limit = "json", convert.CADMaxSTEPBytes
	}
	var count int
	var uploadMiB *int64
	err = tx.QueryRow(ctx, `
        SELECT count(*), coalesce(max(i.size_bytes) FILTER (
            WHERE i.ordinal=0 AND i.format=$2 AND i.object_key<>''),0),
            max(p.upload_mib)
        FROM job_inputs i
        JOIN jobs j ON j.id=i.job_id
        JOIN worker_capabilities c ON c.id=j.capability_id AND c.version=j.capability_version
        JOIN worker_capability_formats f ON f.capability_id=c.id AND f.capability_version=c.version
        JOIN worker_identities w ON w.worker_id=c.worker_id AND w.revoked_at IS NULL
        JOIN worker_sessions s ON s.worker_id=w.worker_id AND s.manifest_sha256=w.manifest_sha256
        JOIN server_settings p ON p.singleton
        WHERE j.id=$1 AND j.source_format=$2 AND j.target_format=$4 AND s.id=$3 AND c.version=1
          AND f.source_format=$2 AND f.target_format=$4 AND f.client_operation=$5
          AND c.client_operation=$5 AND c.legacy_operation=$5 AND c.legacy_engine=j.engine`, jobID, format, sessionID, target, op).
		Scan(&count, &size, &uploadMiB)
	if err != nil {
		return 0, 0, fmt.Errorf("read %s input limits: %w", op, err)
	}
	if uploadMiB != nil {
		limit = min(limit, *uploadMiB<<20)
	}
	if count != 1 || size < 1 || size > limit {
		return 0, 0, nil
	}
	return size, limit, nil
}

// Sniff the same bounded prefixes used at intake and replay them to the
// artifact hash. M4A uses an audio-specific brand distinct from MP4.
func sniffOptimizedMedia(format string, r io.Reader) (string, io.Reader, error) {
	switch format {
	case "mp3", "m4a", "ogg":
		return convert.SniffAudio(r)
	case "mkv", "webm":
		return convert.SniffVideo(r)
	default:
		return convert.Sniff(r)
	}
}
