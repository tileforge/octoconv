-- Keep the latest optional sample per session. A heartbeat without
-- counters clears them, including after a worker downgrade.
ALTER TABLE worker_sessions
    ADD COLUMN process_uptime_seconds bigint,
    ADD COLUMN worker_version text,
    ADD COLUMN cpu_percent double precision,
    ADD COLUMN memory_bytes bigint;

-- Aggregate in the existing leader pass, outside heartbeat and lease writes.
CREATE TABLE worker_usage_minutes (
    minute timestamptz NOT NULL,
    worker_id uuid NOT NULL REFERENCES worker_identities(worker_id) ON DELETE CASCADE,
    cpu_percent double precision,
    memory_bytes bigint,
    PRIMARY KEY (minute, worker_id)
);

CREATE INDEX worker_live_sessions ON worker_sessions(worker_id)
    WHERE closed_at IS NULL;

CREATE INDEX worker_open_holds_by_session
    ON worker_slot_holds (session_id, owner_key) WHERE released_at IS NULL;

CREATE INDEX jobs_protocol_outcomes
    ON jobs (finished_at) INCLUDE (capability_id, capability_version, status, started_at)
    WHERE dispatch_owner = 'protocol' AND status IN ('done', 'failed');
