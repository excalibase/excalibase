-- EXC-941 (EXC-764, R2, P2b): tables every new kind of service shares. A service is a row of its
-- own kind's table; these three hold what is the same for all of them, keyed by the project
-- container and the service, with no kind list to widen when a kind is added.
-- Additions only: the previous binary never reads or writes them.

-- Paused services of kinds the older credit_paused_services table does not accept.
-- old-binary-safe: a new table nothing reads yet
CREATE TABLE IF NOT EXISTS service_pauses (
    org_id       TEXT        NOT NULL,
    container_id TEXT        NOT NULL REFERENCES projects(id) ON DELETE RESTRICT,
    kind         TEXT        NOT NULL,
    service_id   TEXT        NOT NULL,
    service_name TEXT        NOT NULL DEFAULT '',
    paused_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, kind, container_id, service_id)
);
-- old-binary-safe: an index on a new table
CREATE INDEX IF NOT EXISTS idx_service_pauses_service ON service_pauses (container_id, kind, service_id);

-- old-binary-safe: a new table nothing reads yet
CREATE TABLE IF NOT EXISTS service_backups (
    id           TEXT        PRIMARY KEY,
    container_id TEXT        NOT NULL REFERENCES projects(id) ON DELETE RESTRICT,
    kind         TEXT        NOT NULL,
    service_id   TEXT        NOT NULL,
    type         TEXT        NOT NULL DEFAULT '',
    status       TEXT        NOT NULL DEFAULT '',
    size_bytes   BIGINT      NOT NULL DEFAULT 0,
    location     TEXT        NOT NULL DEFAULT '',
    taken_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- old-binary-safe: an index on a new table
CREATE INDEX IF NOT EXISTS idx_service_backups_service ON service_backups (container_id, kind, service_id, taken_at DESC);

-- old-binary-safe: a new table nothing reads yet
CREATE TABLE IF NOT EXISTS service_metrics (
    id                   BIGSERIAL        PRIMARY KEY,
    container_id         TEXT             NOT NULL REFERENCES projects(id) ON DELETE RESTRICT,
    kind                 TEXT             NOT NULL,
    service_id           TEXT             NOT NULL,
    sampled_at           TIMESTAMPTZ      NOT NULL DEFAULT now(),
    cpu_usage_percent    DOUBLE PRECISION NOT NULL DEFAULT 0,
    memory_usage_percent DOUBLE PRECISION NOT NULL DEFAULT 0,
    disk_usage_percent   DOUBLE PRECISION NOT NULL DEFAULT 0,
    extra                JSONB            NOT NULL DEFAULT '{}'
);
-- old-binary-safe: an index on a new table
CREATE INDEX IF NOT EXISTS idx_service_metrics_service ON service_metrics (container_id, kind, service_id, sampled_at DESC);
