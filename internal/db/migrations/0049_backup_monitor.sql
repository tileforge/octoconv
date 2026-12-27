-- Keep the last local heartbeat so a Core restart cannot mask a stopped
-- scheduler. Never store host paths, key material or backup contents.
CREATE TABLE standalone_backup_monitor (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    seen_at timestamptz NOT NULL,
    latest_at timestamptz,
    max_age_hours integer NOT NULL CHECK (max_age_hours BETWEEN 0 AND 8760),
    daily boolean NOT NULL,
    failed boolean NOT NULL
);

ALTER TABLE notification_incidents
    DROP CONSTRAINT notification_incidents_kind_check,
    ADD CONSTRAINT notification_incidents_kind_check
    CHECK (kind IN ('offline','queue','errors','cpu','certificate','storage',
                    'backup_failed','backup_stale','backup_offline')) NOT VALID;
