-- EXC-995: the public port of each sleeping serverless database, routed to the waker on the server holding its disk.
-- old-binary-safe: a new table the previous release never reads or writes
CREATE TABLE IF NOT EXISTS serverless_waker_routes (
    project_id    TEXT PRIMARY KEY,
    node          TEXT NOT NULL,
    port          INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    namespace     TEXT NOT NULL,
    cluster       TEXT NOT NULL,
    service       TEXT NOT NULL,
    waker_address TEXT,
    listening_at  TIMESTAMPTZ,
    -- sleeping: routed, the sleep is under way; asleep: the waker answers; awake: woken, the port goes back
    state         TEXT NOT NULL DEFAULT 'sleeping' CHECK (state IN ('sleeping', 'asleep', 'awake')),
    database_address TEXT,
    state_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (node, port)
);
