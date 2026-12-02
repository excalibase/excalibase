-- One row per behaviour detection run (EXC-844), so a run that could not look
-- is on record and reads differently from a run that found nothing. It also
-- names the running apps the meter had no recent samples for. Pruned by age.
CREATE TABLE IF NOT EXISTS behaviour_runs (
    id BIGSERIAL PRIMARY KEY,
    started_at TIMESTAMPTZ NOT NULL,
    ended_at TIMESTAMPTZ NOT NULL,
    outcome TEXT NOT NULL CHECK (outcome IN ('ok', 'failed')),
    stage TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    unmeasured_count INTEGER NOT NULL DEFAULT 0,
    unmeasured JSONB NOT NULL DEFAULT '[]'
);

CREATE INDEX IF NOT EXISTS idx_behaviour_runs_started ON behaviour_runs(started_at);
