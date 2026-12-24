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
    assignment uuid NOT NULL DEFAULT gen_random_uuid(),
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

-- Older binaries read all rows of operator_events and use a closed action enum.
-- Keep new actions separate and share the sequence for opt-in keyset pagination.
CREATE TABLE notification_events (LIKE operator_events INCLUDING DEFAULTS);
ALTER TABLE notification_events
    ALTER COLUMN id SET DEFAULT nextval(pg_get_serial_sequence('operator_events','id')::regclass),
    ADD PRIMARY KEY(id),
    ADD CHECK (action IN ('notifications.rules','notifications.claimed','notifications.released')),
    ADD CHECK (source = 'api' AND actor_id IS NOT NULL);
