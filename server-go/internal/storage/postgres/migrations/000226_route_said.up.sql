-- When the click, or the job itself, last wrote the state of its project. A state that is newer (state_since, 000209) was
-- written by somebody else, also by an older server that knows no job: the customer has taken the work back.
-- old-binary-safe: the previous release never names this column; a row it leaves alone keeps its value
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS said_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- A delete that was taken back stays taken back: a state counts as newer than the word the job beside it has said. A transaction
-- that has written the job's row itself stamps the time alone. It is the trigger's work, so it holds for the previous release too.
-- old-binary-safe: the same stamp as before, never earlier than it
CREATE OR REPLACE FUNCTION database_instances_state_since() RETURNS TRIGGER AS $$
BEGIN
    NEW.state_since := GREATEST(now(), (SELECT said_at + interval '1 microsecond' FROM due_work
        WHERE kind = 'project' AND project_id = NEW.project_id AND xmin <> pg_current_xact_id()::xid));
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
