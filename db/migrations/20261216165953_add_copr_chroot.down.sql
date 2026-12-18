BEGIN;

DROP INDEX IF EXISTS idx_repository_configurations_copr_project_chroot;
ALTER TABLE repository_configurations DROP COLUMN IF EXISTS copr_chroot;

COMMIT;
