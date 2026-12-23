-- Workflows (EXC-296). All run state lives in the platform database, never in the project's: a project
-- can write its own database, and a restore of it would replay side effects. Every table is keyed by the
-- database id, child tables by (project_id, parent id) so that a row cannot point into another project,
-- and everything goes with the project by cascade.
-- old-binary-safe: the foreign keys to database_instances take a short lock on it; fail fast instead of queueing
SET LOCAL lock_timeout = '10s';

CREATE TABLE IF NOT EXISTS workflows (
    id               TEXT PRIMARY KEY,
    project_id       TEXT NOT NULL REFERENCES database_instances(project_id) ON DELETE CASCADE,
    slug             TEXT NOT NULL,
    name             TEXT NOT NULL DEFAULT '',
    current_revision INT NOT NULL,
    enabled          BOOLEAN NOT NULL DEFAULT TRUE,
    created_by       TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at       TIMESTAMPTZ,
    UNIQUE (project_id, id)
);
-- A deleted workflow gives its slug back.
-- old-binary-safe: the table is new in this file, no earlier release writes it
CREATE UNIQUE INDEX IF NOT EXISTS idx_workflows_live_slug ON workflows (project_id, slug) WHERE deleted_at IS NULL;

-- Revisions are never updated: an execution pins one.
CREATE TABLE IF NOT EXISTS workflow_revisions (
    project_id  TEXT NOT NULL REFERENCES database_instances(project_id) ON DELETE CASCADE,
    workflow_id TEXT NOT NULL,
    revision    INT NOT NULL,
    source_yaml TEXT NOT NULL CHECK (octet_length(source_yaml) <= 262144),
    compiled    JSONB NOT NULL DEFAULT '{}'::jsonb,
    checksum    TEXT NOT NULL DEFAULT '',
    created_by  TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (workflow_id, revision),
    FOREIGN KEY (project_id, workflow_id) REFERENCES workflows (project_id, id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS workflow_executions (
    id              TEXT PRIMARY KEY,
    project_id      TEXT NOT NULL REFERENCES database_instances(project_id) ON DELETE CASCADE,
    workflow_id     TEXT NOT NULL,
    revision        INT NOT NULL,
    state           TEXT NOT NULL CHECK (state IN ('QUEUED','RUNNING','PAUSED','KILLING','SUCCESS','WARNING','FAILED','KILLED')),
    trigger_kind    TEXT NOT NULL,
    trigger_key     TEXT NOT NULL DEFAULT '',
    trigger_payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    idempotency_key TEXT,
    inputs          JSONB NOT NULL DEFAULT '{}'::jsonb,
    deadline_at     TIMESTAMPTZ,
    started_by      TEXT NOT NULL DEFAULT '',
    error_summary   TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    started_at      TIMESTAMPTZ,
    ended_at        TIMESTAMPTZ,
    UNIQUE (project_id, id),
    UNIQUE (project_id, workflow_id, idempotency_key),
    FOREIGN KEY (project_id, workflow_id) REFERENCES workflows (project_id, id) ON DELETE CASCADE,
    FOREIGN KEY (workflow_id, revision) REFERENCES workflow_revisions (workflow_id, revision) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_workflow_executions_project ON workflow_executions (project_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_workflow_executions_workflow ON workflow_executions (project_id, workflow_id, state);
CREATE INDEX IF NOT EXISTS idx_workflow_executions_deadline ON workflow_executions (deadline_at) WHERE deadline_at IS NOT NULL AND ended_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_workflow_executions_queued ON workflow_executions (created_at) WHERE state = 'QUEUED';

-- A task run is also its own queue entry.
CREATE TABLE IF NOT EXISTS workflow_task_runs (
    id               TEXT PRIMARY KEY,
    project_id       TEXT NOT NULL REFERENCES database_instances(project_id) ON DELETE CASCADE,
    execution_id     TEXT NOT NULL,
    task_key         TEXT NOT NULL,
    task_type        TEXT NOT NULL,
    is_error_handler BOOLEAN NOT NULL DEFAULT FALSE,
    iteration_index  INT NOT NULL DEFAULT 0,
    position         INT NOT NULL DEFAULT 0,
    state            TEXT NOT NULL CHECK (state IN ('WAITING','DORMANT','QUEUED','RUNNING','PAUSED','SUCCESS','WARNING','FAILED','TIMED_OUT','KILLED','SKIPPED')),
    state_reason     TEXT NOT NULL DEFAULT '',
    attempt_count    INT NOT NULL DEFAULT 0,
    max_attempts     INT NOT NULL DEFAULT 1,
    timeout_seconds  INT NOT NULL DEFAULT 0,
    allow_failure    BOOLEAN NOT NULL DEFAULT FALSE,
    available_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    lease_token      TEXT,
    lease_expires_at TIMESTAMPTZ,
    outputs          JSONB,
    error_message    TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at       TIMESTAMPTZ,
    ended_at         TIMESTAMPTZ,
    UNIQUE (project_id, id),
    UNIQUE (execution_id, task_key, iteration_index),
    FOREIGN KEY (project_id, execution_id) REFERENCES workflow_executions (project_id, id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_workflow_task_runs_due ON workflow_task_runs (available_at) WHERE state = 'QUEUED';
CREATE INDEX IF NOT EXISTS idx_workflow_task_runs_lease ON workflow_task_runs (lease_expires_at) WHERE state = 'RUNNING';
CREATE INDEX IF NOT EXISTS idx_workflow_task_runs_execution ON workflow_task_runs (execution_id);

CREATE TABLE IF NOT EXISTS workflow_attempts (
    project_id    TEXT NOT NULL REFERENCES database_instances(project_id) ON DELETE CASCADE,
    task_run_id   TEXT NOT NULL,
    attempt_no    INT NOT NULL,
    state         TEXT NOT NULL CHECK (state IN ('RUNNING','SUCCESS','FAILED','TIMED_OUT','KILLED','LOST')),
    error_message TEXT NOT NULL DEFAULT '',
    log_tail      TEXT NOT NULL DEFAULT '' CHECK (octet_length(log_tail) <= 65536),
    started_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ended_at      TIMESTAMPTZ,
    PRIMARY KEY (task_run_id, attempt_no),
    FOREIGN KEY (project_id, task_run_id) REFERENCES workflow_task_runs (project_id, id) ON DELETE CASCADE
);

-- Append-only.
CREATE TABLE IF NOT EXISTS workflow_state_history (
    id           BIGSERIAL PRIMARY KEY,
    project_id   TEXT NOT NULL REFERENCES database_instances(project_id) ON DELETE CASCADE,
    execution_id TEXT NOT NULL,
    task_run_id  TEXT,
    attempt_no   INT,
    from_state   TEXT NOT NULL DEFAULT '',
    to_state     TEXT NOT NULL,
    reason       TEXT NOT NULL DEFAULT '',
    actor        TEXT NOT NULL,
    at           TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (project_id, execution_id) REFERENCES workflow_executions (project_id, id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_workflow_state_history_execution ON workflow_state_history (execution_id, id);
