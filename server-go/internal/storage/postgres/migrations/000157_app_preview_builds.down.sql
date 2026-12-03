DROP INDEX IF EXISTS idx_site_builds_app_preview;
ALTER TABLE site_builds DROP COLUMN IF EXISTS app_preview_id;
