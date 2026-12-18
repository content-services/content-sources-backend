BEGIN;

ALTER TABLE repository_configurations
    ADD COLUMN IF NOT EXISTS copr_chroot TEXT DEFAULT NULL;

-- A Copr project with chroots for multiple RHEL versions is fine: each (project, chroot) pair is
-- its own row. Rows with a NULL copr_chroot are excluded by the WHERE clause and cannot trip this
-- index.
CREATE UNIQUE INDEX IF NOT EXISTS idx_repository_configurations_copr_project_chroot
    ON repository_configurations (org_id, copr_project_id, copr_chroot)
    WHERE copr_project_id IS NOT NULL AND copr_chroot IS NOT NULL AND deleted_at IS NULL;

COMMIT;
