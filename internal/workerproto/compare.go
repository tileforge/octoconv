package workerproto

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"strconv"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/jobs"
)

const (
	DrawingCompareCapability = "octoconv.compare.caddraw"
	CompareCapability        = "octoconv.compare.cad"
	CompareOperation         = "compare"
)

func IsCompareCapability(id string) bool {
	return id == CompareCapability || id == DrawingCompareCapability
}

func CompareTarget(source string) string {
	switch source {
	case "step":
		return "glb"
	case "pdf", "dxf":
		return "png"
	}
	return ""
}

func ComparePair(source, target string) bool { return target != "" && CompareTarget(source) == target }

func compareRoute(id, source, target string) bool {
	return ComparePair(source, target) && ((id == CompareCapability && target == "glb") || (id == DrawingCompareCapability && target == "png"))
}
func (m Match) MatchesComparePair(source, target string) bool {
	return m.MatchesCompare() && compareRoute(m.CapabilityID, source, target)
}

func (m Match) MatchesCompare() bool {
	return IsCompareCapability(m.CapabilityID) && m.CapabilityVersion == 1 && m.ClientOperation == CompareOperation && m.LegacyOperation == CompareOperation && m.LegacyEngine == convert.EngineCAD
}

func ValidCompareOptions(raw []byte) bool { return ValidCompareOptionsFor("step", raw) }

// Decode exact integer tokens, preserving the same semantics as the worker.
func ValidCompareOptionsFor(source string, raw []byte) bool {
	var opts map[string]jsontext.Value
	if jsonv2.Unmarshal(raw, &opts) != nil || opts == nil {
		return false
	}
	for k, v := range opts {
		switch k {
		case "align":
			if string(v) != "true" && string(v) != "false" {
				return false
			}
		case "page", "revision_page":
			n, err := strconv.Atoi(string(v))
			if source != "pdf" || err != nil || n < 1 || n > 1000 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// All three files belong to the same attempt. Never accept a partial diff.
func matchCompareArtifacts(arts []completeArtifact, limit int64) ([]completeArtifact, bool) {
	return matchComparison(arts, limit, "glb")
}
func matchComparison(arts []completeArtifact, limit int64, target string) ([]completeArtifact, bool) {
	primaryLimit := int64(64 << 20)
	if target == "png" {
		primaryLimit = 16 << 20
	} else if target != "glb" {
		return nil, false
	}
	if len(arts) != 3 {
		return nil, false
	}
	pieces := make([]completeArtifact, 3)
	for _, a := range arts {
		i, typ := integerToken(a.Ordinal)
		if typ != numOK || i < 0 || i >= 3 || pieces[i].Role != "" {
			return nil, false
		}
		if a.Role != [3]string{"primary", jobs.OutputRoleReport, jobs.OutputRolePreview}[i] || a.Format != [3]string{target, "json", "png"}[i] || a.ContentType != convert.MIMEType(a.Format) || !hex64.MatchString(a.SHA256) {
			return nil, false
		}
		n, k := integerToken(a.ByteSize)
		if k != numOK || n <= 0 || n > min(limit, [3]int64{primaryLimit, 1 << 20, 8 << 20}[i]) {
			return nil, false
		}
		pieces[i] = a
	}
	return pieces, true
}
