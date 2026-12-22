-- New administrative actions extend the closed set without rewriting the log.
ALTER TABLE operator_events DROP CONSTRAINT operator_events_action_check;
ALTER TABLE operator_events ADD CONSTRAINT operator_events_action_check CHECK (action IN (
    'client.created', 'client.enabled', 'client.disabled', 'key.issued', 'key.revoked',
    'limits.changed', 'limits.mode', 'worker.paused', 'worker.resumed', 'worker.drained',
    'worker.revoked', 'worker.certificate_revoked', 'worker.invitation_issued', 'worker.invitation_canceled',
    'preset.created', 'preset.updated', 'preset.deactivated', 'workflow.published', 'job.canceled'
)) NOT VALID;
