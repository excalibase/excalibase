-- Bug 58: the old sessions a password reset still has to end on a database copy that was not ready. One row per
-- project and copy; the row goes with its project.
-- old-binary-safe: a new table the previous release never reads or writes
CREATE TABLE IF NOT EXISTS pending_session_ends (
    project_id TEXT NOT NULL REFERENCES database_instances(project_id) ON DELETE CASCADE,
    pod        TEXT NOT NULL,
    roles      TEXT[] NOT NULL,
    wal_position TEXT NOT NULL,
    reset_at   TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (project_id, pod)
);
