-- EXC-966: what the SSH bastion did. A session row is written when the
-- control plane allows a tunnel open, in the same call, so a flood cannot hide
-- an open; the bastion reports only the close and byte counts later. No
-- foreign keys: the copies of the fingerprint and email keep the history after
-- a key, an account or a project is gone. Rows are kept 90 days.
CREATE TABLE IF NOT EXISTS ssh_tunnel_sessions (
    id              TEXT PRIMARY KEY,
    key_id          TEXT        NOT NULL,
    key_fingerprint TEXT        NOT NULL,
    user_id         TEXT        NOT NULL,
    user_email_copy TEXT        NOT NULL DEFAULT '',
    project_id      TEXT        NOT NULL,
    engine          TEXT        NOT NULL,
    port            INTEGER     NOT NULL,
    client_ip       TEXT        NOT NULL,
    opened_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    checked_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    closed_at       TIMESTAMPTZ,
    bytes_in        BIGINT      NOT NULL DEFAULT 0,
    bytes_out       BIGINT      NOT NULL DEFAULT 0,
    close_reason    TEXT        NOT NULL DEFAULT '',
    CONSTRAINT ssh_tunnel_sessions_bytes CHECK (bytes_in >= 0 AND bytes_out >= 0)
);

CREATE INDEX IF NOT EXISTS idx_ssh_tunnel_sessions_project_opened ON ssh_tunnel_sessions (project_id, opened_at);
CREATE INDEX IF NOT EXISTS idx_ssh_tunnel_sessions_opened ON ssh_tunnel_sessions (opened_at);
-- Open rows no recheck has seen for a while are closed as lost.
CREATE INDEX IF NOT EXISTS idx_ssh_tunnel_sessions_unclosed ON ssh_tunnel_sessions (checked_at) WHERE closed_at IS NULL;

-- Failed logins and refused opens, counted per address per minute. Pre-auth
-- noise is unbounded, so the rows recorded in any one minute are capped and
-- what the cap turned away is counted in ssh_auth_event_overflow. Kept 14 days.
CREATE TABLE IF NOT EXISTS ssh_auth_events (
    id          BIGSERIAL PRIMARY KEY,
    ts          TIMESTAMPTZ NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    outcome     TEXT        NOT NULL,
    reason      TEXT        NOT NULL DEFAULT '',
    key_id      TEXT,
    user_id     TEXT,
    fingerprint TEXT,
    client_ip   TEXT        NOT NULL,
    count       INTEGER     NOT NULL DEFAULT 1,
    CONSTRAINT ssh_auth_events_count CHECK (count >= 1)
);

CREATE INDEX IF NOT EXISTS idx_ssh_auth_events_recorded ON ssh_auth_events (recorded_at);

CREATE TABLE IF NOT EXISTS ssh_auth_event_overflow (
    minute  TIMESTAMPTZ PRIMARY KEY,
    dropped BIGINT NOT NULL DEFAULT 0
);
