BEGIN;

ALTER TABLE coverage_reports
    ADD COLUMN IF NOT EXISTS created_by VARCHAR(255),
    ADD COLUMN IF NOT EXISTS filename TEXT;

CREATE INDEX IF NOT EXISTS idx_coverage_reports_org_created_by ON coverage_reports (org_id, created_by);

COMMIT;
