-- Pauses affect dispatch only. No new public job state or deadline changes.
ALTER TABLE jobs ADD COLUMN queue_paused boolean NOT NULL DEFAULT false;

CREATE INDEX jobs_protocol_dispatch_idx
    ON jobs (capability_id, capability_version, priority DESC, created_at, id)
    WHERE dispatch_owner = 'protocol' AND status = 'queued' AND NOT queue_paused;

-- Across capabilities the operator view also needs paused jobs.
CREATE INDEX jobs_protocol_list_idx
    ON jobs (priority DESC, created_at, id)
    WHERE dispatch_owner = 'protocol' AND status = 'queued';

ALTER TABLE operator_events DROP CONSTRAINT operator_events_action_check;
ALTER TABLE operator_events ADD CONSTRAINT operator_events_action_check CHECK (action IN (
    'client.created', 'client.enabled', 'client.disabled', 'key.issued', 'key.revoked',
    'limits.changed', 'limits.mode', 'worker.paused', 'worker.resumed', 'worker.drained',
    'worker.revoked', 'worker.certificate_revoked', 'worker.invitation_issued', 'worker.invitation_canceled',
    'preset.created', 'preset.updated', 'preset.deactivated', 'workflow.published', 'job.canceled',
    'storage.retention_changed', 'job.priority_changed', 'job.paused', 'job.resumed'
)) NOT VALID;
