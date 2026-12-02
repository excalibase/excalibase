DROP TABLE IF EXISTS abuse_review_events;
DROP FUNCTION IF EXISTS abuse_review_events_is_append_only();
ALTER TABLE abuse_review DROP COLUMN IF EXISTS triage_note;
