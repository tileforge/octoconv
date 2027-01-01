-- Keep the digest verified at HELLO. Existing sessions have no such proof.
ALTER TABLE worker_sessions ADD COLUMN manifest_sha256 text
    CHECK (manifest_sha256 ~ '^[0-9a-f]{64}$');
