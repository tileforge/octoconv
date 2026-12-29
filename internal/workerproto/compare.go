package workerproto

import (
	jsonv2 "encoding/json/v2"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/jobs"
)

const (
	CompareCapability = "octoconv.compare.cad"
	CompareOperation  = "compare"
)

func ComparePair(source, target string) bool { return source == "step" && target == "glb" }
func (m Match) MatchesCompare() bool {
	return m.CapabilityID == CompareCapability && m.CapabilityVersion == 1 && m.ClientOperation == CompareOperation && m.LegacyOperation == CompareOperation && m.LegacyEngine == convert.EngineCAD
}

// Reject duplicate keys, nulls, and any transform other than rigid alignment.
func ValidCompareOptions(raw []byte) bool {
	var opts map[string]any
	if jsonv2.Unmarshal(raw, &opts) != nil || opts == nil {
		return false
	}
	_, ok := opts["align"].(bool)
	return len(opts) == 0 || len(opts) == 1 && ok
}

// All three files belong to the same attempt. Never accept a partial diff.
func matchCompareArtifacts(arts []completeArtifact, limit int64) ([]completeArtifact, bool) {
	if len(arts) != 3 {
		return nil, false
	}
	pieces := make([]completeArtifact, 3)
	for _, a := range arts {
		i, typ := integerToken(a.Ordinal)
		if typ != numOK || i < 0 || i >= 3 || pieces[i].Role != "" {
			return nil, false
		}
		if a.Role != [3]string{"primary", jobs.OutputRoleReport, jobs.OutputRolePreview}[i] || a.Format != [3]string{"glb", "json", "png"}[i] || a.ContentType != convert.MIMEType(a.Format) || !hex64.MatchString(a.SHA256) {
			return nil, false
		}
		n, k := integerToken(a.ByteSize)
		if k != numOK || n <= 0 || n > min(limit, [3]int64{64 << 20, 1 << 20, 8 << 20}[i]) {
			return nil, false
		}
		pieces[i] = a
	}
	return pieces, true
}
