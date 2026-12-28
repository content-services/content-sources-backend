BEGIN;

ALTER TABLE coverage_report_sessions DROP COLUMN initial_report_uuid;

COMMIT;
