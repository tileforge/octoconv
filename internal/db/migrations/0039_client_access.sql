-- Retain the two existing CLI slots and their hashes unchanged.
ALTER TABLE clients
    ADD COLUMN disabled_at timestamptz,
    ADD COLUMN secondary_key_id uuid,
    ADD COLUMN secondary_issued_at timestamptz;

CREATE TABLE client_api_keys (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id uuid NOT NULL REFERENCES clients(id) ON DELETE CASCADE,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80 AND lower(name) NOT IN ('primary', 'secondary')),
    key_hash text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz
);
CREATE INDEX client_api_keys_owner ON client_api_keys (client_id, created_at);
CREATE UNIQUE INDEX client_api_keys_active_name ON client_api_keys (client_id, lower(name))
    WHERE revoked_at IS NULL;
