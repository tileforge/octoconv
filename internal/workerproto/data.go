package workerproto

import (
	jsonv2 "encoding/json/v2"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tileforge/octoconv/internal/convert"
)

var cutoutBackground = regexp.MustCompile(`^(?:transparent|white|#[0-9a-fA-F]{6})$`)

const (
	FingerprintOperation  = "fingerprint"
	FingerprintCapability = "octoconv.fingerprint.cad"
	CutoutOperation       = "cutout"
	CutoutCapability      = "octoconv.cutout.image"
	MaxCutoutBytes        = 16 << 20
	MaxCutoutOutput       = 64 << 20
	DiagramOperation      = "diagram"
	DiagramCapability     = "octoconv.diagram.document"
	MaxDiagramBytes       = 256 << 10
	TabularOperation      = "tabular"
	TabularCapability     = "octoconv.tabular.document"
	SearchableOperation   = "searchable"
	SearchableCapability  = "octoconv.searchable.ocr"
	MaxTableBytes         = 16 << 20
	MaxTableOutput        = 32 << 20
)

func DataEngine(op string) string {
	switch op {
	case FingerprintOperation:
		return convert.EngineCAD
	case CutoutOperation:
		return convert.EngineImage
	case TabularOperation, DiagramOperation:
		return convert.EngineDocument
	case SearchableOperation:
		return convert.EngineOCR
	}
	return ""
}
func IsDataCapability(id string) bool {
	return id == FingerprintCapability || id == OptimizeAVCapability || id == OptimizeImageCapability || id == OptimizeDocumentCapability || id == CutoutCapability || id == DiagramCapability || id == TabularCapability || id == SearchableCapability
}
func (m Match) MatchesData(op string) bool {
	if op == OptimizeOperation {
		return m.CapabilityVersion == 1 && m.ClientOperation == op && m.LegacyOperation == op &&
			((m.CapabilityID == OptimizeAVCapability && m.LegacyEngine == convert.EngineAV) ||
				(m.CapabilityID == OptimizeImageCapability && m.LegacyEngine == convert.EngineImage) ||
				(m.CapabilityID == OptimizeDocumentCapability && m.LegacyEngine == convert.EngineDocument))
	}
	return m.CapabilityVersion == 1 && m.ClientOperation == op && m.LegacyOperation == op && m.LegacyEngine == DataEngine(op) &&
		((op == FingerprintOperation && m.CapabilityID == FingerprintCapability) || (op == CutoutOperation && m.CapabilityID == CutoutCapability) || (op == DiagramOperation && m.CapabilityID == DiagramCapability) || (op == TabularOperation && m.CapabilityID == TabularCapability) || (op == SearchableOperation && m.CapabilityID == SearchableCapability))
}

func DataPairs(op string) [][2]string {
	var out [][2]string
	switch op {
	case FingerprintOperation:
		return [][2]string{{"step", "json"}}
	case OptimizeOperation:
		for _, format := range []string{"jpg", "png", "webp", "pdf", "mp4", "mov", "mkv", "webm", "mp3", "m4a", "ogg"} {
			out = append(out, [2]string{format, format})
		}
	case CutoutOperation:
		for _, from := range []string{"jpg", "png", "webp"} {
			for _, target := range []string{"png", "webp"} {
				out = append(out, [2]string{from, target})
			}
		}
	case DiagramOperation:
		for _, from := range []string{"mmd", "puml", "dot"} {
			for _, target := range []string{"svg", "png"} {
				out = append(out, [2]string{from, target})
			}
		}
	case SearchableOperation:
		for _, from := range []string{"pdf", "jpg", "png", "tiff", "webp"} {
			out = append(out, [2]string{from, "pdf"})
		}
	case TabularOperation:
		formats := []string{"csv", "xlsx", "json", "parquet"}
		for _, from := range formats {
			for _, to := range formats {
				if from != to {
					out = append(out, [2]string{from, to})
				}
			}
		}
	}
	return out
}
func DataPair(op, source, target string) bool {
	for _, p := range DataPairs(op) {
		if p[0] == source && p[1] == target {
			return true
		}
	}
	return false
}

func ValidDataOptions(op, source, target string, raw []byte) bool {
	if op == OptimizeOperation {
		return DataPair(op, source, target) && validOptimizeOptions(source, raw)
	}
	var opts map[string]any
	if !DataPair(op, source, target) || jsonv2.Unmarshal(raw, &opts) != nil || opts == nil {
		return false
	}
	for k, value := range opts {
		if op == DiagramOperation && k == "scale" && target == "png" {
			scale, ok := value.(float64)
			if !ok || (scale != 1 && scale != 2 && scale != 3) {
				return false
			}
			continue
		}
		v, ok := value.(string)
		if !ok {
			return false
		}
		switch {
		case op == CutoutOperation && k == "background":
			if !cutoutBackground.MatchString(v) {
				return false
			}
		case op == DiagramOperation && k == "background":
			if v != "white" && v != "transparent" {
				return false
			}
		case op == SearchableOperation && k == "language":
			if v != "eng" && v != "rus" && v != "eng+rus" && v != "rus+eng" {
				return false
			}
		case op == TabularOperation && k == "delimiter" && (source == "csv" || target == "csv"):
			if v != "comma" && v != "semicolon" && v != "tab" {
				return false
			}
		case op == TabularOperation && k == "sheet" && source == "xlsx":
			if strings.TrimSpace(v) == "" || utf8.RuneCountInString(v) > 31 || strings.IndexFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) != -1 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Reapproval may narrow the approved schema while a job is queued.
func dataAssignmentOK(op, source, target string, raw, schema []byte) bool {
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if !ValidDataOptions(op, source, target, raw) {
		return false
	}
	var params map[string]any
	return jsonv2.Unmarshal(raw, &params) == nil && ValidateParameters(schema, params) == nil
}
