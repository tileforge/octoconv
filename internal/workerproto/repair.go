package workerproto

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"

	"github.com/tileforge/octoconv/internal/convert"
)

const (
	RepairCapability = "octoconv.repair.cad"
	RepairOperation  = "repair"
)

func RepairPair(source, target string) bool { return source == "stl" && target == "stl" }

func (m Match) MatchesRepair() bool {
	return m.CapabilityID == RepairCapability && m.CapabilityVersion == 1 && m.ClientOperation == RepairOperation && m.LegacyOperation == RepairOperation && m.LegacyEngine == convert.EngineCAD
}

// A geometry-changing option must be an explicit boolean, never coerced.
func ValidRepairOptions(raw []byte) bool {
	var opts map[string]jsontext.Value
	if jsonv2.Unmarshal(raw, &opts) != nil || opts == nil {
		return false
	}
	v := string(opts["fill_holes"])
	return len(opts) == 0 || len(opts) == 1 && (v == "true" || v == "false")
}
