-- Builds of pull request previews of apps (EXC-660). A preview of an app is named in its own column, so a site
-- preview's foreign key, cleanup and indexes stay exactly as they were: this only adds. The server checks that the
-- preview exists when it queues a build and deletes a preview's builds with it.
ALTER TABLE site_builds ADD COLUMN IF NOT EXISTS app_preview_id TEXT;
CREATE INDEX IF NOT EXISTS idx_site_builds_app_preview ON site_builds(app_preview_id) WHERE app_preview_id IS NOT NULL;
