-- Live schedule triggers (EXC-296). They are derived from each workflow's current revision.
-- old-binary-safe: the foreign keys to database_instances take a short lock on it; fail fast instead of queueing
SET LOCAL lock_timeout = '10s';

CREATE TABLE IF NOT EXISTS workflow_triggers (
    project_id     TEXT NOT NULL REFERENCES database_instances(project_id) ON DELETE CASCADE,
    workflow_id    TEXT NOT NULL,
    trigger_id     TEXT NOT NULL,
    cron           TEXT NOT NULL,
    timezone       TEXT NOT NULL DEFAULT '',
    recover_missed TEXT NOT NULL CHECK (recover_missed IN ('none', 'last', 'all')),
    next_fire_at   TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (workflow_id, trigger_id),
    FOREIGN KEY (project_id, workflow_id) REFERENCES workflows(project_id, id) ON DELETE CASCADE
);
-- old-binary-safe: the table is new in this file, no earlier release writes it
CREATE INDEX IF NOT EXISTS idx_workflow_triggers_due ON workflow_triggers (next_fire_at);

-- Which revision the live triggers of a workflow came from.
CREATE TABLE IF NOT EXISTS workflow_trigger_sync (
    workflow_id TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL REFERENCES database_instances(project_id) ON DELETE CASCADE,
    revision    INT NOT NULL,
    FOREIGN KEY (project_id, workflow_id) REFERENCES workflows(project_id, id) ON DELETE CASCADE
);
