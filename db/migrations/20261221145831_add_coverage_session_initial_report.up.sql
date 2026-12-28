BEGIN;

ALTER TABLE coverage_report_sessions
    ADD COLUMN initial_report_uuid UUID REFERENCES coverage_reports(uuid) ON DELETE SET NULL;

CREATE INDEX idx_coverage_report_sessions_initial_report_uuid
    ON coverage_report_sessions (initial_report_uuid) WHERE initial_report_uuid IS NOT NULL;

COMMIT;
