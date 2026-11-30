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
