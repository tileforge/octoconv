-- Request metadata belongs to the job, separate from engine options.
-- SQL NULL preserves the protocol path for old and non-opted-in jobs.
ALTER TABLE jobs ADD COLUMN preview jsonb;
