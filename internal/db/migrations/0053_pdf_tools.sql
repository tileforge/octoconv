-- Accept ordered PDF tasks without changing existing single-file jobs.
ALTER TABLE jobs DROP CONSTRAINT jobs_operation_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_operation_check
    CHECK (operation IN ('convert','extract','archive','inspect','render','sanitize','storyboard','pdf')) NOT VALID;
ALTER TABLE presets DROP CONSTRAINT presets_operation_check;
ALTER TABLE presets ADD CONSTRAINT presets_operation_check
    CHECK (operation IN ('convert','extract','archive','inspect','render','sanitize','storyboard','pdf')) NOT VALID;
