-- Profile reconciliation owns dispatch_enabled. Only an operator may clear
-- a pause, even if a profile is removed and later added again.
ALTER TABLE worker_identities ADD COLUMN operator_paused boolean NOT NULL DEFAULT false;
