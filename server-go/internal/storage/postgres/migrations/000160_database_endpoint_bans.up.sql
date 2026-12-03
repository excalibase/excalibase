-- Blocked client addresses of one project's public database port (EXC-923).
-- Every ban expires (expires_at NOT NULL); a sweeper removes the lapsed rows.
-- Additive. Read only while the dbguard flag is on, except by the sweeper, which clears lapsed bans after the flag is turned off.
CREATE TABLE IF NOT EXISTS database_endpoint_bans (
    project_id TEXT        NOT NULL,
    cidr       TEXT        NOT NULL,
    reason     TEXT        NOT NULL,
    origin     TEXT        NOT NULL,
    note       TEXT        NOT NULL DEFAULT '',
    created_by TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    hits       BIGINT      NOT NULL DEFAULT 0,
    PRIMARY KEY (project_id, cidr),
    CONSTRAINT database_endpoint_bans_reason CHECK (reason IN ('manual', 'failed_logins', 'too_many_connections')),
    CONSTRAINT database_endpoint_bans_origin CHECK (origin IN ('admin', 'auto')),
    CONSTRAINT database_endpoint_bans_expiry CHECK (expires_at > created_at)
);
CREATE INDEX IF NOT EXISTS database_endpoint_bans_expires ON database_endpoint_bans (expires_at);
