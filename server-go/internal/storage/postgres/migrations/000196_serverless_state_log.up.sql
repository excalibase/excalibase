-- EXC-996: every change of a serverless database's sleep state, appended with the database clock, so the credit meter bills compute by the minute.
-- old-binary-safe: a new table the previous release never reads or writes
CREATE TABLE IF NOT EXISTS serverless_state_log (
    id         BIGSERIAL PRIMARY KEY,
    project_id TEXT NOT NULL,
    state      TEXT NOT NULL CHECK (state IN ('sleeping', 'asleep', 'awake')),
    at         TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
-- old-binary-safe: a new index on the new table
CREATE INDEX IF NOT EXISTS serverless_state_log_project_at ON serverless_state_log (project_id, at, id);
-- old-binary-safe: a function that only appends to the new table; a dropped route reads as awake
CREATE OR REPLACE FUNCTION serverless_state_log_append() RETURNS trigger AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        INSERT INTO serverless_state_log (project_id, state) VALUES (OLD.project_id, 'awake');
    ELSIF TG_OP = 'INSERT' OR NEW.state IS DISTINCT FROM OLD.state THEN
        INSERT INTO serverless_state_log (project_id, state) VALUES (NEW.project_id, NEW.state);
    END IF;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;
-- old-binary-safe: a trigger that only appends; the previous release writes the routes table not at all
DROP TRIGGER IF EXISTS serverless_state_log_trigger ON serverless_waker_routes;
-- old-binary-safe: a trigger that only appends; the previous release writes the routes table not at all
CREATE TRIGGER serverless_state_log_trigger AFTER INSERT OR UPDATE OR DELETE ON serverless_waker_routes
    FOR EACH ROW EXECUTE FUNCTION serverless_state_log_append();
