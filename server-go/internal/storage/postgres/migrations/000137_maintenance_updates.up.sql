-- Automatic patch updates of customer databases inside their maintenance window (EXC-751).
-- One row per run: what moved from which image to which, and how it ended.
-- A project has at most one running update; a window occurrence runs a project at most once.
CREATE TABLE IF NOT EXISTS maintenance_updates (
    id          TEXT        PRIMARY KEY,
    project_id  TEXT        NOT NULL REFERENCES database_instances(project_id) ON DELETE CASCADE,
    engine      TEXT        NOT NULL,
    major       TEXT        NOT NULL,
    from_image  TEXT        NOT NULL,
    to_image    TEXT        NOT NULL,
    status      TEXT        NOT NULL,
    window_start TIMESTAMPTZ NOT NULL,
    error       TEXT        NOT NULL DEFAULT '',
    started_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS maintenance_updates_one_running_idx
    ON maintenance_updates (project_id) WHERE status = 'RUNNING';
CREATE UNIQUE INDEX IF NOT EXISTS maintenance_updates_one_per_window_idx
    ON maintenance_updates (project_id, window_start);
CREATE INDEX IF NOT EXISTS maintenance_updates_project_started_idx
    ON maintenance_updates (project_id, started_at DESC);

-- Why the last automatic update skipped a database, shown to its owner; one row per project.
CREATE TABLE IF NOT EXISTS maintenance_skips (
    project_id TEXT        PRIMARY KEY REFERENCES database_instances(project_id) ON DELETE CASCADE,
    reason     TEXT        NOT NULL,
    skipped_at TIMESTAMPTZ NOT NULL
);

-- That an owner named their own choice of taking part, through the maintenance-window PUT.
-- Only rows without one are moved by the backfill; an older release does not write it.
CREATE TABLE IF NOT EXISTS maintenance_choices (
    project_id TEXT        PRIMARY KEY REFERENCES database_instances(project_id) ON DELETE CASCADE,
    chosen_at  TIMESTAMPTZ NOT NULL
);

-- One row once the default-on backfill has run for the install (see BackfillMaintenanceDefault).
CREATE TABLE IF NOT EXISTS maintenance_default_backfill (
    id      INT         PRIMARY KEY CHECK (id = 1),
    done_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Every database takes part in the automatic patch updates unless its owner opts out.
-- The column held FALSE for every database that never chose, so those move to TRUE.
-- The flag has always been off in prod, so no owner could have opted out through a live surface.
-- The code always writes the column, so its SQL default is not touched.
-- A pod of the previous release still writes FALSE for a database created while both releases run;
-- the backfill runs again, once, when the flag is first switched on (BackfillMaintenanceDefault).
-- old-binary-safe: a one-off move of rows nobody chose; an old release writing FALSE in the same minutes is moved again by the one-shot backfill when the flag is switched on
UPDATE database_instances SET auto_minor_version_upgrade = TRUE WHERE auto_minor_version_upgrade IS NOT TRUE;
