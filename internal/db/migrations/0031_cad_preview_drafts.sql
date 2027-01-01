-- A reservation precedes the object write. Even an interrupted upload can
-- be swept without changing the lifetime of the job or its final artifacts.
CREATE TABLE cad_preview_drafts (
    attempt_id uuid PRIMARY KEY,
    job_id uuid NOT NULL,
    size_px integer CHECK (size_px BETWEEN 256 AND 512),
    expires_at timestamptz NOT NULL DEFAULT (now() + interval '60 seconds')
);
CREATE INDEX cad_preview_drafts_job_idx ON cad_preview_drafts(job_id);
CREATE INDEX cad_preview_drafts_expiry_idx ON cad_preview_drafts(expires_at);
