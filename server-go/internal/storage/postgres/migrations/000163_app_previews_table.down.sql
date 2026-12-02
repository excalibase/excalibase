DROP TABLE IF EXISTS app_previews;
DROP INDEX IF EXISTS idx_apps_preview_of;
ALTER TABLE apps DROP COLUMN IF EXISTS preview_of;
