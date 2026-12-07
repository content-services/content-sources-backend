BEGIN;

DROP INDEX IF EXISTS idx_coverage_reports_org_created_by;
ALTER TABLE coverage_reports
    DROP COLUMN IF EXISTS filename,
    DROP COLUMN IF EXISTS created_by;

COMMIT;
