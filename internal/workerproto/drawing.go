package workerproto

import (
	jsonv2 "encoding/json/v2"

	"github.com/tileforge/octoconv/internal/convert"
)

const (
	DrawingCapability = "octoconv.drawing.cad"
	DrawingOperation  = "drawing"
)

func DrawingPair(source, target string) bool {
	return (source == "step" || source == "iges" || source == "stl") && (target == "pdf" || target == "svg")
}

func (m Match) MatchesDrawing() bool {
	return m.CapabilityID == DrawingCapability && m.CapabilityVersion == 1 && m.ClientOperation == DrawingOperation && m.LegacyOperation == DrawingOperation && m.LegacyEngine == convert.EngineCAD
}

func ValidDrawingOptions(source string, raw []byte) bool {
	var opts map[string]any
	if jsonv2.Unmarshal(raw, &opts) != nil || opts == nil {
		return false
	}
	for key, v := range opts {
		switch key {
		case "sheet":
			if v != "a3" && v != "a4" {
				return false
			}
		case "projection":
			if v != "first_angle" && v != "third_angle" {
				return false
			}
		case "hidden_lines":
			if _, ok := v.(bool); !ok {
				return false
			}
		case "assume_unit":
			if source != "stl" {
				return false
			}
			switch v {
			case "mm", "cm", "m", "inch", "foot", "micrometre":
			default:
				return false
			}
		default:
			return false
		}
	}
	return true
}
