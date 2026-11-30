-- Fixed-window counters every replica shares, so a limit holds across replicas instead of
-- multiplying with them. The key is a hash of the limit's scope and key, so any length fits an index.
-- A window ends at expires_at; the leader deletes ended ones in batches.
CREATE TABLE IF NOT EXISTS shared_rate_limits (
    key          TEXT        PRIMARY KEY,
    hits         INT         NOT NULL,
    window_start TIMESTAMPTZ NOT NULL,
    expires_at   TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS shared_rate_limits_expires_at_idx ON shared_rate_limits (expires_at);
