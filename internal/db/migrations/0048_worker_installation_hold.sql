-- Profile reconciliation and operator pause changes must not release a
-- replacement before the host has verified every role. Existing rows
-- receive a constant default and keep their current dispatch behavior.
ALTER TABLE worker_identities ADD COLUMN installer_paused boolean NOT NULL DEFAULT false;
