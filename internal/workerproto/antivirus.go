package workerproto

import (
	"encoding/json"
	"errors"

	"github.com/google/uuid"
)

const ScanAttemptSeconds = 35

const AntivirusCapability = "octoconv.scan.antivirus"

func (m Match) MatchesAntivirus() bool {
	native := m.LegacyOperation == "" && m.LegacyEngine == ""
	return native && m.ClientOperation == "scan" && m.CapabilityID == AntivirusCapability && m.CapabilityVersion == 1
}

func validateAntivirus(p parsedManifest) error {
	match := Match{CapabilityID: p.id, CapabilityVersion: p.version, ClientOperation: p.clientOperation,
		LegacyOperation: p.legacyOp, LegacyEngine: p.legacyEngine}
	if !match.MatchesAntivirus() || len(p.formats) != 1 || p.formats[0].source != "file" || p.formats[0].target != "json" {
		return errors.New("approve manifest: invalid antivirus capability")
	}
	return nil
}

func validScanOptions(schema, raw []byte) bool {
	var params map[string]any
	if json.Unmarshal(raw, &params) != nil || len(params) != 3 {
		return false
	}
	scope, _ := params["scope"].(string)
	digest, _ := params["digest"].(string)
	id, err := uuid.Parse(scope)
	policy := params["policy"]
	if err != nil || id == uuid.Nil || len(digest) != 64 {
		return false
	}
	if policy != "optional" && policy != "required" {
		return false
	}
	return ValidateParameters(schema, params) == nil
}
