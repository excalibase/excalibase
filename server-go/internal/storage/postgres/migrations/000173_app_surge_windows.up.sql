-- The second set of copies a blue-green switch keeps warm beside the serving ones is billed for the time it runs (EXC-918).
-- One row per switch: the history entry that serves while the copies are warm, when they started, when they are due to stop,
-- when they ended if sooner, and what they reserve. The org is written with the row, and there is no foreign key, so
-- deleting the app never deletes time that is still to be billed.
CREATE TABLE IF NOT EXISTS app_surge_windows (
    deploy_id    TEXT PRIMARY KEY,
    project_id   TEXT NOT NULL,
    app_id       TEXT NOT NULL,
    org_id       TEXT NOT NULL,
    started_at   TIMESTAMPTZ NOT NULL,
    until_at     TIMESTAMPTZ NOT NULL,
    ended_at     TIMESTAMPTZ,
    cpu_milli    BIGINT NOT NULL,
    memory_bytes BIGINT NOT NULL,
    CONSTRAINT app_surge_windows_ordered CHECK (until_at >= started_at AND until_at - started_at <= INTERVAL '24 hours' AND cpu_milli >= 0 AND memory_bytes >= 0)
);

CREATE INDEX IF NOT EXISTS idx_app_surge_windows_org ON app_surge_windows (org_id, started_at);
CREATE INDEX IF NOT EXISTS idx_app_surge_windows_open ON app_surge_windows (project_id, app_id) WHERE ended_at IS NULL;
