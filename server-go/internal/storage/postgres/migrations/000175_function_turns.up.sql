-- One row per function while a deploy, delete or redeploy of it is running (EXC-31): the lease that keeps two
-- control-plane replicas from changing one function at once. A row holds no connection; it names its owner and when
-- the holder must have stopped, by the database's clock. The row is deleted when the turn ends, and an expired one is
-- taken over by the next caller.
CREATE TABLE IF NOT EXISTS function_turns (
    project_id  TEXT NOT NULL,
    function_id TEXT NOT NULL,
    owner       TEXT NOT NULL,
    expires_at  TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (project_id, function_id)
);

CREATE INDEX IF NOT EXISTS idx_function_turns_expires ON function_turns(expires_at);
