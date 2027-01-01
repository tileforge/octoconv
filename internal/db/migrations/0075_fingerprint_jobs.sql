ALTER TABLE jobs DROP CONSTRAINT jobs_operation_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_operation_check CHECK
    (operation IN ('convert','extract','archive','inspect','render','sanitize','storyboard','pdf','template','compare','repair','drawing','tabular','searchable','diagram','cutout','optimize')
     OR (operation='fingerprint' AND engine='cad' AND client_id IS NOT NULL AND dispatch_owner='protocol')
     OR (operation='scan' AND engine='antivirus' AND client_id IS NULL AND dispatch_owner='protocol')) NOT VALID;
