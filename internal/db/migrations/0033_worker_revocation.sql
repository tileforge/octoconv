-- An operator withdrawal survives certificate renewal and repeated bootstrap.
ALTER TABLE worker_identities ADD COLUMN revoked_at timestamptz;
