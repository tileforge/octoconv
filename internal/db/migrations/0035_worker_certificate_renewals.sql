-- One successor per certificate. The initial serial identifies a replica
-- across rotations, independently of other replicas with the same UUID.
CREATE TABLE worker_certificate_renewals (
    issuer_sha256   text NOT NULL,
    previous_serial text NOT NULL,
    next_serial     text NOT NULL,
    initial_serial  text NOT NULL,
    worker_id       uuid NOT NULL REFERENCES worker_identities (worker_id) ON DELETE CASCADE,
    certificate_der bytea NOT NULL,
    PRIMARY KEY (issuer_sha256, previous_serial),
    UNIQUE (issuer_sha256, next_serial),
    CHECK (previous_serial <> next_serial)
);

CREATE INDEX worker_renewals_replica ON worker_certificate_renewals (issuer_sha256, initial_serial);
