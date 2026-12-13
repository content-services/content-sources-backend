BEGIN;

ALTER TABLE coverage_reports
    DROP CONSTRAINT IF EXISTS fk_coverage_reports_session,
    DROP COLUMN IF EXISTS session_uuid;

DROP TABLE IF EXISTS coverage_report_sessions;

COMMIT;
