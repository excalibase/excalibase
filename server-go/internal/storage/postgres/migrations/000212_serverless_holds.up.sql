-- EXC-1164: the operations that hold a serverless database awake; a hold lapses unless renewed.
-- old-binary-safe: a new table the previous release never reads or writes
CREATE TABLE IF NOT EXISTS serverless_holds (
    project_id TEXT NOT NULL,
    owner      TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (project_id, owner)
);
