-- Fixed-window counters every replica shares, so a limit holds across replicas instead of
-- multiplying with them. Rows expire with their window; the leader deletes the dead ones.
CREATE TABLE IF NOT EXISTS shared_rate_limits (
    key          TEXT             PRIMARY KEY,
    hits         INT              NOT NULL,
    window_start TIMESTAMPTZ      NOT NULL,
    window_secs  DOUBLE PRECISION NOT NULL
);

CREATE INDEX IF NOT EXISTS shared_rate_limits_window_start_idx ON shared_rate_limits (window_start);
