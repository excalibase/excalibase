-- Live previews of apps (EXC-660): one per pull request, at its own hostname. The hidden app row that runs
-- a preview is kept in preview_app_id once the next step makes it.
CREATE TABLE IF NOT EXISTS app_previews (
    id             TEXT PRIMARY KEY,
    app_id         TEXT NOT NULL,
    project_id     TEXT NOT NULL,
    number         INTEGER NOT NULL CHECK (number > 0),
    hostname       TEXT NOT NULL UNIQUE,
    status         TEXT NOT NULL CHECK (status IN ('BUILDING', 'READY', 'FAILED', 'REMOVING')),
    commit_sha     TEXT NOT NULL DEFAULT '',
    deployed_sha   TEXT,
    failure_reason TEXT,
    preview_app_id TEXT,
    created_by     TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL,
    updated_at     TIMESTAMPTZ NOT NULL,
    FOREIGN KEY (project_id, app_id) REFERENCES apps(project_id, id) ON DELETE CASCADE,
    UNIQUE (project_id, app_id, number)
);
CREATE INDEX IF NOT EXISTS idx_app_previews_project ON app_previews(project_id);

-- Live previews one project may hold; the plan's own number, edited with the rest of the plan.
ALTER TABLE tier_configs ADD COLUMN IF NOT EXISTS max_app_previews INTEGER NOT NULL DEFAULT 1;
UPDATE tier_configs SET max_app_previews = 3 WHERE tier IN ('STANDARD', 'ENTERPRISE');
