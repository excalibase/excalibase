-- preview is an apps row whose preview_of names its parent; it is hidden from the app list and the app cap.
ALTER TABLE apps ADD COLUMN IF NOT EXISTS preview_of TEXT;
-- No foreign key from a preview app to its parent: a new constraint on apps would stop the previous release from running
-- against this schema. The store orders a parent delete against a preview being made by a row lock instead.
CREATE INDEX IF NOT EXISTS idx_apps_preview_of ON apps(project_id, preview_of) WHERE preview_of IS NOT NULL;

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
    created_by     TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL,
    updated_at     TIMESTAMPTZ NOT NULL,
    container_id   TEXT,
    FOREIGN KEY (project_id, app_id) REFERENCES apps(project_id, id) ON DELETE CASCADE,
    UNIQUE (project_id, app_id, number)
);
CREATE INDEX IF NOT EXISTS idx_app_previews_project ON app_previews(project_id);
-- Container-level like site_previews: the insert fills container_id from the project's database row.
-- old-binary-safe: a table made by this migration, so no previous binary writes it
DROP TRIGGER IF EXISTS t4_container_id ON app_previews;
-- old-binary-safe: a table made by this migration, so no previous binary writes it
CREATE TRIGGER t4_container_id BEFORE INSERT ON app_previews FOR EACH ROW EXECUTE FUNCTION fill_container_id();
