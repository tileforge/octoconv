-- One dedicated object bucket per installation. Lock this row to order
-- lifecycle writes across Core replicas and concurrent operator changes.
CREATE TABLE storage_retention (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    revision uuid NOT NULL DEFAULT gen_random_uuid(),
    default_days integer NOT NULL CHECK (default_days BETWEEN 1 AND 106751),
    custom boolean NOT NULL DEFAULT false,
    uploads_days integer NOT NULL CHECK (uploads_days BETWEEN 0 AND 106751),
    results_days integer NOT NULL CHECK (results_days BETWEEN 0 AND 106751),
    -- Once an operator edits the rules, reconcile live S3 state on each restart.
    guard_inputs boolean NOT NULL DEFAULT false,
    applied boolean NOT NULL DEFAULT false,
    CHECK (custom OR (uploads_days = default_days AND results_days = default_days))
);

ALTER TABLE operator_events DROP CONSTRAINT operator_events_action_check;
ALTER TABLE operator_events ADD CONSTRAINT operator_events_action_check CHECK (action IN (
    'client.created', 'client.enabled', 'client.disabled', 'key.issued', 'key.revoked',
    'limits.changed', 'limits.mode', 'worker.paused', 'worker.resumed', 'worker.drained',
    'worker.revoked', 'worker.certificate_revoked', 'worker.invitation_issued', 'worker.invitation_canceled',
    'preset.created', 'preset.updated', 'preset.deactivated', 'workflow.published', 'job.canceled',
    'storage.retention_changed'
)) NOT VALID;
