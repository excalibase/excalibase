-- One row per kind and project says when that project's scheduled work is next
-- due (EXC-424), so replicas read this table instead of walking every
-- project's database. A row is held by one replica at a time under a lease.
CREATE TABLE IF NOT EXISTS due_work (
    kind TEXT NOT NULL CHECK (kind IN ('function_tasks', 'function_cron', 'backup')),
    project_id TEXT NOT NULL,
    due_at TIMESTAMPTZ NOT NULL,
    -- the earliest time work was announced while a replica held the row
    wake_due TIMESTAMPTZ,
    -- a schedule re-timed while a replica held the row: its completion arms this
    rearm_due TIMESTAMPTZ,
    lease_owner TEXT,
    lease_expires_at TIMESTAMPTZ,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (kind, project_id)
);

CREATE INDEX IF NOT EXISTS idx_due_work_due ON due_work(due_at);
