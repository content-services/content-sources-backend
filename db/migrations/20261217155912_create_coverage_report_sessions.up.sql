BEGIN;

CREATE TABLE IF NOT EXISTS coverage_report_sessions (
    uuid UUID PRIMARY KEY,
    org_id TEXT NOT NULL,
    created_by TEXT,
    display_name TEXT NOT NULL,
    tracking_status TEXT NOT NULL DEFAULT 'disabled',
    last_report_uuid UUID,
    last_analyzed_at TIMESTAMP WITH TIME ZONE,
    initial_covered_count INTEGER,
    notification_checkpoint_covered_count INTEGER,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    CONSTRAINT tracking_requires_latest_report CHECK (tracking_status <> 'active' OR last_report_uuid IS NOT NULL)
);

ALTER TABLE coverage_reports
    ADD COLUMN IF NOT EXISTS session_uuid UUID;

ALTER TABLE coverage_reports
    DROP CONSTRAINT IF EXISTS fk_coverage_reports_session,
    ADD CONSTRAINT fk_coverage_reports_session
        FOREIGN KEY (session_uuid) REFERENCES coverage_report_sessions(uuid) ON DELETE SET NULL;

ALTER TABLE coverage_report_sessions
    DROP CONSTRAINT IF EXISTS fk_coverage_report_sessions_last_report,
    ADD CONSTRAINT fk_coverage_report_sessions_last_report
        FOREIGN KEY (last_report_uuid) REFERENCES coverage_reports(uuid) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_coverage_reports_session_uuid
    ON coverage_reports (session_uuid);
CREATE INDEX IF NOT EXISTS idx_coverage_report_sessions_last_report_uuid
    ON coverage_report_sessions (last_report_uuid);
CREATE INDEX IF NOT EXISTS idx_coverage_report_sessions_org_created_by
    ON coverage_report_sessions (org_id, created_by);

COMMIT;
