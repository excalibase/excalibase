-- Pull request previews of apps (EXC-660): which pull requests of an app's repository get a preview, and the
-- Admin's opt-ins. The same JSON shape as site_git_connections.preview_settings; an empty object is off.
ALTER TABLE app_git_connections ADD COLUMN IF NOT EXISTS preview_settings JSONB NOT NULL DEFAULT '{}'::jsonb;

-- Live pull request previews one app may hold, edited with the rest of the plan (owner 2026-12-02: Free 1, Standard 3).
ALTER TABLE tier_configs ADD COLUMN IF NOT EXISTS max_app_previews INTEGER NOT NULL DEFAULT 1;
-- old-binary-safe: the previous release's tier upsert never names max_app_previews, so a later plan edit by it leaves these values alone
UPDATE tier_configs SET max_app_previews = 3 WHERE tier = 'STANDARD';
-- old-binary-safe: same as above for the Enterprise plan
UPDATE tier_configs SET max_app_previews = 10 WHERE tier = 'ENTERPRISE';
