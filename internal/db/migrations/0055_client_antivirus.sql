-- This is a server-side policy. Requests cannot opt out of required scanning.
ALTER TABLE clients ADD COLUMN antivirus_mode text NOT NULL DEFAULT 'disabled';
ALTER TABLE clients ADD CONSTRAINT clients_antivirus_check
    CHECK (antivirus_mode IN ('disabled','optional','required')) NOT VALID;
