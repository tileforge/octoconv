-- A separate operation keeps video-to-image conversions and their presets unchanged.
ALTER TABLE jobs DROP CONSTRAINT jobs_operation_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_operation_check
    CHECK (operation IN ('convert','extract','archive','inspect','render','sanitize','storyboard')) NOT VALID;
ALTER TABLE presets DROP CONSTRAINT presets_operation_check;
ALTER TABLE presets ADD CONSTRAINT presets_operation_check
    CHECK (operation IN ('convert','extract','archive','inspect','render','sanitize','storyboard')) NOT VALID;
