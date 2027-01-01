-- Only the opening and closing snapshots can be pending. Delivery workers
-- transfer them separately so a queue error cannot roll back the inbox.
ALTER TABLE notification_incidents ADD COLUMN webhook_pending jsonb;
CREATE INDEX notification_pending_hooks ON notification_incidents(version)
    WHERE webhook_pending IS NOT NULL;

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
