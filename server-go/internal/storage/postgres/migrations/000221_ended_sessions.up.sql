-- EXC-1325. App sign-ins that are over: access tokens carrying the session id are refused until expires_at,
-- when they have all expired. Expired rows are deleted on write. The previous release neither reads nor
-- writes this table.
CREATE TABLE IF NOT EXISTS ended_sessions (
    project_id TEXT        NOT NULL,
    session_id UUID        NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (project_id, session_id)
);
CREATE INDEX IF NOT EXISTS idx_ended_sessions_expires_at ON ended_sessions (expires_at);
