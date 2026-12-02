-- preview is an apps row whose preview_of names its parent; it is hidden from the app list and the app cap.
ALTER TABLE apps ADD COLUMN IF NOT EXISTS preview_of TEXT;
-- A parent app cannot go while a preview app of it exists: the preview holds a container, so the previews
-- are removed first and a delete that could not clean them stops here instead of leaving an app no row owns.
-- NO ACTION, not RESTRICT: dropping a project's apps in one statement still works, parent and previews together.
ALTER TABLE apps DROP CONSTRAINT IF EXISTS apps_preview_of_fk;
ALTER TABLE apps ADD CONSTRAINT apps_preview_of_fk FOREIGN KEY (project_id, preview_of) REFERENCES apps(project_id, id);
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
    FOREIGN KEY (project_id, app_id) REFERENCES apps(project_id, id) ON DELETE CASCADE,
    UNIQUE (project_id, app_id, number)
);
CREATE INDEX IF NOT EXISTS idx_app_previews_project ON app_previews(project_id);
