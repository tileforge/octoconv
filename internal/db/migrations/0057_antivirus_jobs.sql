-- Scan jobs are private protocol work. Only the receipt has a client owner,
-- so no job endpoint can grant an input link or expose a staged file.
ALTER TABLE jobs DROP CONSTRAINT jobs_engine_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_engine_check CHECK
    (engine IN ('image','document','av','cad','archive','probe','html','audio','ocr','pandoc','tectonic','antivirus')) NOT VALID;
ALTER TABLE jobs DROP CONSTRAINT jobs_operation_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_operation_check CHECK
    (operation IN ('convert','extract','archive','inspect','render','sanitize','storyboard','pdf')
     OR (operation='scan' AND engine='antivirus' AND client_id IS NULL AND dispatch_owner='protocol')) NOT VALID;
CREATE TABLE antivirus_reports (
    id uuid PRIMARY KEY,
    client_id uuid REFERENCES clients(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    remove_after timestamptz NOT NULL DEFAULT now()+interval '2 minutes',
    removed_at timestamptz,
    report jsonb
);
CREATE INDEX antivirus_cleanup ON antivirus_reports(remove_after) WHERE removed_at IS NULL;
CREATE INDEX antivirus_expiry ON antivirus_reports(created_at);
