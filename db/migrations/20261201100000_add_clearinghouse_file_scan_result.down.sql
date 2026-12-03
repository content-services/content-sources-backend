BEGIN;

ALTER TABLE clearinghouse_upload_files
    DROP COLUMN IF EXISTS findings_summary,
    DROP COLUMN IF EXISTS not_scanned_reason,
    DROP COLUMN IF EXISTS scan_status;

COMMIT;
