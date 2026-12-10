BEGIN;

ALTER TABLE coverage_demand_signals
    ADD COLUMN IF NOT EXISTS coverage_report_uuid UUID,
    ADD COLUMN IF NOT EXISTS upload_sha256 TEXT;

COMMIT;
