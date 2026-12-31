package workerproto

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"

	"github.com/tileforge/octoconv/internal/convert"
)

const (
	OptimizeOperation          = "optimize"
	OptimizeImageCapability    = "octoconv.optimize.image"
	OptimizeDocumentCapability = "octoconv.optimize.document"
	MaxOptimizeBytes           = 100 << 20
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
	if source == "pdf" {
		return convert.EngineDocument
	}
	return convert.EngineImage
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
	if mode == "lossless" {
		return !quality
	}
	return source == "jpg" || source == "webp" || source == "pdf" && !quality
}
