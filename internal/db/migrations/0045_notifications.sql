-- Optional mTLS metadata, populated by HELLO. Old sessions stay valid.
ALTER TABLE worker_sessions ADD COLUMN cert_expires_at timestamptz;

-- Track the start of the current queue wait independently of priority edits.
ALTER TABLE jobs ADD COLUMN queued_since timestamptz;
CREATE FUNCTION track_queue_wait() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status = 'queued' AND (OLD.status <> 'queued'
       OR (OLD.queue_paused AND NOT NEW.queue_paused)
       OR OLD.step_id IS DISTINCT FROM NEW.step_id) THEN
        NEW.queued_since = clock_timestamp();
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER track_queue_wait BEFORE UPDATE OF status,queue_paused,step_id
    ON jobs FOR EACH ROW EXECUTE FUNCTION track_queue_wait();

CREATE TABLE notification_rules (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    revision uuid NOT NULL DEFAULT gen_random_uuid(),
    offline_minutes integer NOT NULL DEFAULT 1 CHECK (offline_minutes BETWEEN 0 AND 1440),
    queue_minutes integer NOT NULL DEFAULT 5 CHECK (queue_minutes BETWEEN 0 AND 1440),
    error_percent integer NOT NULL DEFAULT 20 CHECK (error_percent BETWEEN 0 AND 100),
    cpu_percent integer NOT NULL DEFAULT 90 CHECK (cpu_percent BETWEEN 0 AND 10000),
    certificate_days integer NOT NULL DEFAULT 0 CHECK (certificate_days BETWEEN 0 AND 365),
    storage_minutes integer NOT NULL DEFAULT 1 CHECK (storage_minutes BETWEEN 0 AND 1440),
    checked_at timestamptz
);
INSERT INTO notification_rules DEFAULT VALUES;

-- A version is published only when an incident opens or closes. Updating
-- observations cannot flood the inbox or undo an operator's read marker.
CREATE SEQUENCE notification_version;
CREATE TABLE notification_incidents (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    worker_id uuid NOT NULL,
    capability text NOT NULL,
    engine text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('offline','queue','errors','cpu','certificate','storage')),
    source text NOT NULL CHECK (source IN ('workers','queue','monitoring','storage')),
    threshold integer NOT NULL,
    started_at timestamptz NOT NULL DEFAULT now(),
    opened_at timestamptz,
    changed_at timestamptz NOT NULL DEFAULT now(),
    closed_at timestamptz,
    reason text NOT NULL DEFAULT '',
    version bigint UNIQUE,
    initial jsonb NOT NULL,
    sample jsonb NOT NULL,
    acknowledged_by uuid,
    acknowledged_at timestamptz
);
CREATE UNIQUE INDEX notification_active ON notification_incidents (worker_id,kind) WHERE closed_at IS NULL;
CREATE INDEX notification_expiry ON notification_incidents (closed_at) WHERE closed_at IS NOT NULL;
CREATE TABLE notification_reads (
    incident_id uuid NOT NULL REFERENCES notification_incidents(id) ON DELETE CASCADE,
    client_id uuid NOT NULL,
    version bigint NOT NULL,
    PRIMARY KEY (incident_id,client_id)
);

ALTER TABLE operator_events DROP CONSTRAINT operator_events_action_check;
ALTER TABLE operator_events ADD CONSTRAINT operator_events_action_check CHECK (action IN (
    'client.created', 'client.enabled', 'client.disabled', 'key.issued', 'key.revoked',
    'limits.changed', 'limits.mode', 'worker.paused', 'worker.resumed', 'worker.drained',
    'worker.revoked', 'worker.certificate_revoked', 'worker.invitation_issued', 'worker.invitation_canceled',
    'preset.created', 'preset.updated', 'preset.deactivated', 'workflow.published', 'job.canceled',
    'storage.retention_changed', 'job.priority_changed', 'job.paused', 'job.resumed', 'settings.changed',
    'notifications.rules', 'notifications.claimed', 'notifications.released'
)) NOT VALID;
