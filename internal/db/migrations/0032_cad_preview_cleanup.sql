-- Keep the unique attempt reservation after removing the object. Failed
-- deletions take their turn behind drafts that have already expired.
ALTER TABLE cad_preview_drafts
    ADD COLUMN object_removed boolean NOT NULL DEFAULT false,
    ADD COLUMN last_delete_attempt_at timestamptz;

DROP INDEX cad_preview_drafts_expiry_idx;
CREATE INDEX cad_preview_drafts_cleanup_idx
    ON cad_preview_drafts (COALESCE(last_delete_attempt_at, expires_at), attempt_id)
    WHERE NOT object_removed;
CREATE INDEX cad_preview_drafts_removed_idx
    ON cad_preview_drafts (attempt_id) WHERE object_removed;
