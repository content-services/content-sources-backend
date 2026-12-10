BEGIN;

-- Deleted submissions have no files left; restore the furthest status they reached.
UPDATE clearinghouse_uploads
SET status = CASE
    WHEN processed_at IS NOT NULL THEN 'processed'
    WHEN submitted_at IS NOT NULL THEN 'submitted'
    ELSE 'pending'
END
WHERE status = 'deleted';

UPDATE clearinghouse_uploads SET status = 'pending' WHERE status = 'stale';

ALTER TABLE clearinghouse_uploads DROP COLUMN IF EXISTS deleted_at;

ALTER TABLE clearinghouse_uploads
    DROP CONSTRAINT IF EXISTS clearinghouse_uploads_status_check,
    ADD CONSTRAINT clearinghouse_uploads_status_check
        CHECK (status IN ('pending', 'submitted', 'processed'));

COMMIT;
