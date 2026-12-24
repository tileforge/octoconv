-- The scanner publishes each transition in its existing transaction. Only
-- a destination digest and the exact public payload survive a restart.
CREATE TABLE notification_outbox (
    version bigint PRIMARY KEY,
    incident_id uuid NOT NULL REFERENCES notification_incidents(id) ON DELETE CASCADE,
    destination bytea NOT NULL CHECK (octet_length(destination) = 32),
    body bytea NOT NULL,
    attempts smallint NOT NULL DEFAULT 0 CHECK (attempts BETWEEN 0 AND 5),
    due_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL DEFAULT now() + interval '24 hours'
);
CREATE INDEX notification_outbox_due ON notification_outbox (destination, due_at, version);
CREATE INDEX notification_outbox_incident ON notification_outbox (incident_id, version);
CREATE INDEX notification_outbox_expiry ON notification_outbox (expires_at);
