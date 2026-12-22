-- EXC-1105: when a secret variable is removed from an app, its vault entry is deleted after a short grace,
-- once the platform sees nothing needs it any more. The vault records no write time, so the platform keeps its
-- own: the first time it finds an entry unreferenced it writes a row here, and deletes the entry only on a later
-- sweep that finds the row old enough and the value unchanged. It is kept here, not in the vault, so no vault
-- listing or read can ever show it. The row goes with its app.
-- old-binary-safe: a new table the previous release never reads or writes
CREATE TABLE IF NOT EXISTS app_secret_reap_marks (
    project_id TEXT NOT NULL,
    app_id     TEXT NOT NULL,
    path       TEXT NOT NULL,
    since      TIMESTAMPTZ NOT NULL,
    salt       TEXT NOT NULL,
    digest     TEXT NOT NULL,
    PRIMARY KEY (project_id, app_id, path),
    FOREIGN KEY (project_id, app_id) REFERENCES apps(project_id, id) ON DELETE CASCADE
);
