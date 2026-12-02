-- Pull request previews of apps (EXC-660): which pull requests of an app's repository get a preview, and the
-- Admin's opt-ins. The same JSON shape as site_git_connections.preview_settings; an empty object is off.
ALTER TABLE app_git_connections ADD COLUMN IF NOT EXISTS preview_settings JSONB NOT NULL DEFAULT '{}'::jsonb;
