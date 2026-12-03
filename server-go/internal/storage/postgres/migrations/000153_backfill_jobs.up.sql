-- One row per batched backfill (EXC-935): what to run, the key range it covers
-- and the last batch committed, so a run resumes after a restart. Rows are
-- always read with their project id, so one project never sees another's job.
CREATE TABLE IF NOT EXISTS backfill_jobs (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL,
    dialect TEXT NOT NULL CHECK (dialect IN ('postgres', 'mysql')),
    schema_name TEXT NOT NULL DEFAULT '',
    table_name TEXT NOT NULL,
    key_column TEXT NOT NULL,
    statement TEXT NOT NULL,
    batch_size INTEGER NOT NULL CHECK (batch_size > 0),
    pause_ms INTEGER NOT NULL DEFAULT 0 CHECK (pause_ms >= 0),
    status TEXT NOT NULL CHECK (status IN ('running', 'waiting_for_lock', 'done', 'stopped', 'failed')),
    first_key TEXT NOT NULL DEFAULT '',
    last_key TEXT NOT NULL DEFAULT '',
    has_last BOOLEAN NOT NULL DEFAULT FALSE,
    end_key TEXT NOT NULL DEFAULT '',
    rows_done BIGINT NOT NULL DEFAULT 0,
    batches INTEGER NOT NULL DEFAULT 0,
    message TEXT NOT NULL DEFAULT '',
    stop_requested BOOLEAN NOT NULL DEFAULT FALSE,
    -- Grows each time a runner takes the job over; a runner saves only under its own.
    run_generation BIGINT NOT NULL DEFAULT 0,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_backfill_jobs_project ON backfill_jobs(project_id, created_at DESC);

-- One live backfill per table, so two never fight over the same rows.
CREATE UNIQUE INDEX IF NOT EXISTS idx_backfill_jobs_one_active
    ON backfill_jobs(project_id, schema_name, table_name)
    WHERE status IN ('running', 'waiting_for_lock');
