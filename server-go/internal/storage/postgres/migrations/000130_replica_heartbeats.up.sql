-- Which control-plane replicas are alive. Each replica upserts its own row every few seconds through a
-- connection outside the request pool, so a replica whose pool is exhausted still shows as alive.
CREATE TABLE IF NOT EXISTS replica_heartbeats (
    replica   TEXT        PRIMARY KEY,
    last_seen TIMESTAMPTZ NOT NULL DEFAULT now()
);
