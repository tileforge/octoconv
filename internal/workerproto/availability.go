package workerproto

import "context"

// FormatOwner binds an exact operation and format pair to its approved
// identity. Unlike Lookup, this read also covers roles that cannot dispatch.
type FormatOwner struct {
	Match
	Source, Target string
	State          string
}

func (r *Repo) FormatOwners(ctx context.Context) ([]FormatOwner, error) {
	rows, err := r.pool.Query(ctx, `WITH live AS (
 SELECT s.worker_id, bool_or(s.manifest_sha256 IS NOT NULL) AS verified
 FROM worker_sessions s JOIN worker_identities i USING(worker_id)
 WHERE s.closed_at IS NULL AND s.drain_at IS NULL AND s.expires_at>now()
 AND (s.cert_expires_at IS NULL OR s.cert_expires_at>now())
 AND coalesce(s.last_heartbeat_at,s.opened_at)>=now()-interval '30 seconds'
 AND (s.manifest_sha256 IS NULL OR s.manifest_sha256=i.manifest_sha256)
 GROUP BY s.worker_id
 )
 SELECT c.worker_id,c.id,c.version,c.client_operation,coalesce(c.legacy_operation,''),coalesce(c.legacy_engine,''),
 f.source_format,f.target_format,coalesce(l.verified,false),
 CASE WHEN i.revoked_at IS NOT NULL OR NOT i.dispatch_enabled THEN 'unavailable'
      WHEN i.operator_paused OR i.installer_paused THEN 'paused'
      WHEN l.worker_id IS NOT NULL THEN 'ready'
      ELSE 'unavailable' END
 FROM worker_capability_formats f
 JOIN worker_capabilities c ON c.id=f.capability_id AND c.version=f.capability_version AND c.client_operation=f.client_operation
 JOIN worker_identities i ON i.worker_id=c.worker_id
 LEFT JOIN live l ON l.worker_id=c.worker_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FormatOwner
	for rows.Next() {
		var row FormatOwner
		var verified bool
		if err = rows.Scan(&row.WorkerID, &row.CapabilityID, &row.CapabilityVersion, &row.ClientOperation, &row.LegacyOperation, &row.LegacyEngine, &row.Source, &row.Target, &verified, &row.State); err != nil {
			return nil, err
		}
		// These roles cannot claim work on a legacy session without the
		// current manifest digest, even when its heartbeat is fresh.
		if row.State == "ready" && !verified && (row.CapabilityID == ImagePDFCapability ||
			row.CapabilityID == DocParseCapability || row.CapabilityID == StoryboardCapability || row.CapabilityID == AntivirusCapability || IsCompareCapability(row.CapabilityID) || row.CapabilityID == RepairCapability || row.CapabilityID == DrawingCapability || IsDataCapability(row.CapabilityID) || row.CapabilityID == TemplateCapability || row.CapabilityID == PDFCapability || previewCapability(row.CapabilityID) ||
			(row.CapabilityID == "octoconv.render.cad" && row.CapabilityVersion >= 3)) {
			row.State = "unavailable"
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
