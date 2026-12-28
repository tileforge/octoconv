package workerproto

import "github.com/tileforge/octoconv/internal/convert"

// DocParseCapability shares document quotas but has its own dispatch identity.
const DocParseCapability = "octoconv.convert.docparse"

// DocParsePair is intentionally outside the static converter registry.
func DocParsePair(op, source, target string) bool {
	return op == convert.OperationConvert && source == "pdf" && (target == "md" || target == "json")
}

// MatchesDocParse requires a protocol-only owner without legacy fallback.
func (m Match) MatchesDocParse() bool {
	return m.CapabilityID == DocParseCapability && m.CapabilityVersion == 1 &&
		m.ClientOperation == convert.OperationConvert && m.LegacyEngine == "" && m.LegacyOperation == ""
}
