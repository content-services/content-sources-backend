BEGIN;

ALTER TABLE clearinghouse_uploads
    DROP CONSTRAINT IF EXISTS clearinghouse_uploads_status_check,
    ADD CONSTRAINT clearinghouse_uploads_status_check
        CHECK (status IN ('pending', 'submitted', 'processed', 'stale', 'deleted'));

-- Set when the cleanup job deleted the submission's files and parsed packages
-- and changed its status to deleted.
ALTER TABLE clearinghouse_uploads ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMP WITH TIME ZONE;

COMMIT;
