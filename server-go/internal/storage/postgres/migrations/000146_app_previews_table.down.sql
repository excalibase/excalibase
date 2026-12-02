-- Refuse while preview apps exist: without the column they would become ordinary apps that count against the cap.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM apps WHERE preview_of IS NOT NULL) THEN
        RAISE EXCEPTION 'remove the apps that run pull request previews before undoing this migration';
    END IF;
END $$;
DROP TABLE IF EXISTS app_previews;
DROP INDEX IF EXISTS idx_apps_preview_of;
ALTER TABLE apps DROP CONSTRAINT IF EXISTS apps_preview_of_fk;
ALTER TABLE apps DROP COLUMN IF EXISTS preview_of;
