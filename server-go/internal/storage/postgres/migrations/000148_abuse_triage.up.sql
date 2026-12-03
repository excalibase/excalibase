-- What the read-only abuse triage agent reported about a behaviour review (EXC-756).
-- Append-only. Each row snapshots the review's key (owner, app, tier bucket, signal), so it
-- outlives the review, and the unique key makes a retried post a no-op. peak_bucket says how far
-- the peak had grown when the agent looked: a review is triaged again only when it reaches a higher one.
CREATE TABLE IF NOT EXISTS abuse_triage (
    id BIGSERIAL PRIMARY KEY,
    review_id BIGINT NOT NULL,
    owner_id TEXT NOT NULL,
    app_id TEXT NOT NULL DEFAULT '',
    bucket TEXT NOT NULL DEFAULT '',
    signal TEXT NOT NULL,
    peak_bucket INTEGER NOT NULL,
    at TIMESTAMPTZ NOT NULL,
    model TEXT NOT NULL,
    verdict TEXT NOT NULL CHECK (verdict IN ('likely_abuse', 'likely_legit', 'unclear')),
    family TEXT NOT NULL,
    confidence TEXT NOT NULL CHECK (confidence IN ('low', 'medium', 'high')),
    basis TEXT NOT NULL CHECK (basis IN ('image_link', 'name_search', 'none')),
    summary TEXT NOT NULL CHECK (char_length(summary) <= 2000),
    sources JSONB NOT NULL DEFAULT '[]',
    UNIQUE (owner_id, app_id, bucket, signal, peak_bucket)
);

CREATE INDEX IF NOT EXISTS idx_abuse_triage_at ON abuse_triage(at);
CREATE INDEX IF NOT EXISTS idx_abuse_triage_review ON abuse_triage(review_id);

-- old-binary-safe: a new function only the new triggers on the new table call; the old release never touches this table
CREATE OR REPLACE FUNCTION abuse_triage_is_append_only() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION '% on % is not allowed: triage reports are append-only', TG_OP, TG_TABLE_NAME
        USING ERRCODE = 'restrict_violation';
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: drops only a trigger on the table this file creates, so no old release has ever used it
DROP TRIGGER IF EXISTS abuse_triage_no_change ON abuse_triage;
CREATE TRIGGER abuse_triage_no_change BEFORE UPDATE OR DELETE ON abuse_triage
    FOR EACH ROW EXECUTE FUNCTION abuse_triage_is_append_only();
-- old-binary-safe: drops only a trigger on the table this file creates, so no old release has ever used it
DROP TRIGGER IF EXISTS abuse_triage_no_truncate ON abuse_triage;
CREATE TRIGGER abuse_triage_no_truncate BEFORE TRUNCATE ON abuse_triage
    FOR EACH STATEMENT EXECUTE FUNCTION abuse_triage_is_append_only();

-- One heartbeat per run of the agent's job, so a job that stopped reads differently from one that found nothing.
CREATE TABLE IF NOT EXISTS abuse_triage_runs (
    id BIGSERIAL PRIMARY KEY,
    started_at TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ NOT NULL,
    seen INTEGER NOT NULL,
    reported INTEGER NOT NULL,
    errors INTEGER NOT NULL,
    outcome TEXT NOT NULL CHECK (outcome IN ('ok', 'error')),
    error TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_abuse_triage_runs_finished ON abuse_triage_runs(finished_at DESC);
