-- EXC-944 B: the service backups of a deleted container are kept here until retained_until, then purged
-- with their stored objects. A container delete moves the rows out of service_backups in its own
-- transaction. A purge that fails counts attempts and backs off through next_attempt_at. container_id is plain text with no key: the container it names is gone.
-- old-binary-safe: a new table nothing in the previous release reads or writes
CREATE TABLE IF NOT EXISTS retained_service_backups (
    id             TEXT        PRIMARY KEY,
    container_id   TEXT        NOT NULL,
    org_id         TEXT        NOT NULL,
    container_name TEXT        NOT NULL DEFAULT '',
    kind           TEXT        NOT NULL,
    service_id     TEXT        NOT NULL,
    type           TEXT        NOT NULL DEFAULT '',
    status         TEXT        NOT NULL DEFAULT '',
    size_bytes     BIGINT      NOT NULL DEFAULT 0,
    location       TEXT        NOT NULL DEFAULT '',
    taken_at       TIMESTAMPTZ NOT NULL,
    deleted_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    retained_until TIMESTAMPTZ NOT NULL,
    attempts        INT         NOT NULL DEFAULT 0,
    last_error      TEXT        NOT NULL DEFAULT '',
    next_attempt_at TIMESTAMPTZ NULL
);
-- old-binary-safe: an index on a new table
CREATE INDEX IF NOT EXISTS idx_retained_service_backups_due ON retained_service_backups (retained_until);
-- old-binary-safe: an index on a new table
CREATE INDEX IF NOT EXISTS idx_retained_service_backups_container ON retained_service_backups (container_id);
