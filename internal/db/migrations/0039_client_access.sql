-- Retain the two existing CLI slots and their hashes unchanged.
ALTER TABLE clients
    ADD COLUMN disabled_at timestamptz,
    ADD COLUMN operator_protected boolean NOT NULL DEFAULT false,
    ADD COLUMN primary_issued_by_api boolean NOT NULL DEFAULT false,
    ADD COLUMN secondary_key_id uuid,
    ADD COLUMN secondary_issued_at timestamptz;

-- Assign a fresh identity even when a previous CLI writes only the digest.
-- An existing secondary keeps its legacy reference until it is replaced.
CREATE FUNCTION identify_secondary_key() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.api_key_hash_secondary IS DISTINCT FROM OLD.api_key_hash_secondary THEN
        NEW.secondary_key_id := gen_random_uuid();
        NEW.secondary_issued_at := now();
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER clients_secondary_issuance
    BEFORE UPDATE OF api_key_hash_secondary ON clients
    FOR EACH ROW EXECUTE FUNCTION identify_secondary_key();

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
