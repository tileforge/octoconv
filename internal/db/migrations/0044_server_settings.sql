-- Store overrides only. NULL inherits the limits of the running Core process.
CREATE TABLE server_settings (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    revision uuid NOT NULL DEFAULT gen_random_uuid(),
    accept_jobs boolean NOT NULL DEFAULT true,
    upload_mib integer CHECK (upload_mib > 0),
    link_minutes integer CHECK (link_minutes BETWEEN 1 AND 15),
    page_size integer CHECK (page_size BETWEEN 1 AND 100)
);
INSERT INTO server_settings DEFAULT VALUES;

ALTER TABLE operator_events DROP CONSTRAINT operator_events_action_check;
ALTER TABLE operator_events ADD CONSTRAINT operator_events_action_check CHECK (action IN (
    'client.created', 'client.enabled', 'client.disabled', 'key.issued', 'key.revoked',
    'limits.changed', 'limits.mode', 'worker.paused', 'worker.resumed', 'worker.drained',
    'worker.revoked', 'worker.certificate_revoked', 'worker.invitation_issued', 'worker.invitation_canceled',
    'preset.created', 'preset.updated', 'preset.deactivated', 'workflow.published', 'job.canceled',
    'storage.retention_changed', 'job.priority_changed', 'job.paused', 'job.resumed', 'settings.changed'
)) NOT VALID;
