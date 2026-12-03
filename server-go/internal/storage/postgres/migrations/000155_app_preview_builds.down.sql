DELETE FROM site_builds WHERE kind = 'app' AND preview_id IS NOT NULL;
DROP INDEX IF EXISTS idx_site_builds_app_one_running;
CREATE UNIQUE INDEX IF NOT EXISTS idx_site_builds_app_one_running ON site_builds(project_id, app_id)
    WHERE status = 'RUNNING' AND app_id IS NOT NULL;
DROP TRIGGER IF EXISTS app_previews_delete_builds ON app_previews;
DROP TRIGGER IF EXISTS site_previews_delete_builds ON site_previews;
DROP FUNCTION IF EXISTS delete_site_preview_builds();
DROP FUNCTION IF EXISTS delete_app_preview_builds();
DROP TRIGGER IF EXISTS site_builds_preview_exists ON site_builds;
DROP FUNCTION IF EXISTS site_builds_preview_exists();
ALTER TABLE site_builds ADD CONSTRAINT site_builds_preview_id_fkey FOREIGN KEY (preview_id) REFERENCES site_previews(id) ON DELETE CASCADE;
