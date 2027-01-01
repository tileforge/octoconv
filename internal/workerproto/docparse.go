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

// OptionalReadySQL gates new work during first installation or reapproval.
// The enclosing query joins worker_capabilities c and worker_identities i.
// Session creation and pulls do not use this predicate, so a paused installer
// can verify a fresh heartbeat before it opens admission.
const OptionalReadySQL = `(c.id NOT IN ('octoconv.convert.docparse','octoconv.storyboard.av','octoconv.pdf.document','octoconv.template.document','octoconv.compare.cad','octoconv.compare.caddraw','octoconv.repair.cad','octoconv.drawing.cad','octoconv.fingerprint.cad','octoconv.optimize.av','octoconv.optimize.image','octoconv.optimize.document','octoconv.cutout.image','octoconv.diagram.document','octoconv.tabular.document','octoconv.searchable.ocr','octoconv.scan.antivirus') OR EXISTS (
 SELECT 1 FROM worker_sessions s
 WHERE s.worker_id = i.worker_id AND s.manifest_sha256 = i.manifest_sha256
 AND s.closed_at IS NULL AND s.drain_at IS NULL AND s.expires_at > now()
 AND (s.cert_expires_at IS NULL OR s.cert_expires_at > now())
 AND coalesce(s.last_heartbeat_at,s.opened_at) >= now() - interval '30 seconds'
))`
