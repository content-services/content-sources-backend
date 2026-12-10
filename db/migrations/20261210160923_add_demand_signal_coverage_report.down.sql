BEGIN;

ALTER TABLE coverage_demand_signals
    DROP COLUMN IF EXISTS upload_sha256,
    DROP COLUMN IF EXISTS coverage_report_uuid;

COMMIT;
