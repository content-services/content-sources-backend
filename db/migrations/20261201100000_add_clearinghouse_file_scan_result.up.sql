BEGIN;

ALTER TABLE clearinghouse_upload_files
    ADD COLUMN IF NOT EXISTS scan_status TEXT
        CHECK (scan_status IN ('scanned', 'partially_scanned', 'not_scanned')),
    ADD COLUMN IF NOT EXISTS not_scanned_reason TEXT,
    ADD COLUMN IF NOT EXISTS findings_summary JSONB;

COMMIT;
