-- Audit trail of what happened to each behaviour review (EXC-844). Append-only:
-- an event is never changed or deleted, and nothing here references the review,
-- app or account, so it outlives all of them, as pruning a dismissed review does.
CREATE TABLE IF NOT EXISTS abuse_review_events (
    id BIGSERIAL PRIMARY KEY,
    review_id BIGINT NOT NULL,
    at TIMESTAMPTZ NOT NULL,
    actor TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL CHECK (action IN ('opened', 'updated', 'escalated', 'dismissed', 'throttled', 'lifted', 'suspended', 'appealed')),
    note TEXT NOT NULL DEFAULT '',
    rule_version TEXT NOT NULL DEFAULT '',
    evidence JSONB NOT NULL DEFAULT '{}'
);

CREATE INDEX IF NOT EXISTS idx_abuse_review_events_review ON abuse_review_events(review_id, id);

-- old-binary-safe: a new function only the new triggers on the new table call; the old release never touches this table
CREATE OR REPLACE FUNCTION abuse_review_events_is_append_only() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION '% on % is not allowed: the review audit trail is append-only', TG_OP, TG_TABLE_NAME
        USING ERRCODE = 'restrict_violation';
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: drops only a trigger on the table this file creates, so no old release has ever used it
DROP TRIGGER IF EXISTS abuse_review_events_no_change ON abuse_review_events;
CREATE TRIGGER abuse_review_events_no_change BEFORE UPDATE OR DELETE ON abuse_review_events
    FOR EACH ROW EXECUTE FUNCTION abuse_review_events_is_append_only();
-- old-binary-safe: drops only a trigger on the table this file creates, so no old release has ever used it
DROP TRIGGER IF EXISTS abuse_review_events_no_truncate ON abuse_review_events;
CREATE TRIGGER abuse_review_events_no_truncate BEFORE TRUNCATE ON abuse_review_events
    FOR EACH STATEMENT EXECUTE FUNCTION abuse_review_events_is_append_only();

-- A slot for a read-only triage reader's note (EXC-756); null until one is written.
ALTER TABLE abuse_review ADD COLUMN IF NOT EXISTS triage_note TEXT;
