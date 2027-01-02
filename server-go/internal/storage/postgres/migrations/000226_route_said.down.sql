CREATE OR REPLACE FUNCTION database_instances_state_since() RETURNS TRIGGER AS $$
BEGIN
    NEW.state_since := now();
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- said_at stays, so that the next up finds what each job has said.
