-- Independent of clients and workers so revoked identities remain identifiable.
CREATE TABLE operator_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    source text NOT NULL CHECK (source IN ('api', 'cli')),
    actor_id uuid,
    actor_name text NOT NULL,
    action text NOT NULL CHECK (action IN (
        'client.created', 'client.enabled', 'client.disabled', 'key.issued', 'key.revoked',
        'limits.changed', 'limits.mode', 'worker.paused', 'worker.resumed', 'worker.drained',
        'worker.revoked', 'worker.certificate_revoked', 'preset.created', 'preset.updated', 'preset.deactivated',
        'workflow.published', 'job.canceled'
    )),
    target_id uuid,
    target_name text NOT NULL,
    details jsonb NOT NULL CHECK (jsonb_typeof(details) = 'object'),
    CHECK ((source = 'api') = (actor_id IS NOT NULL))
);

CREATE INDEX operator_events_category_idx ON operator_events (split_part(action, '.', 1), id DESC);
CREATE INDEX operator_events_target_idx ON operator_events (target_id, id DESC);
CREATE INDEX operator_events_actor_idx ON operator_events (actor_id, id DESC);
