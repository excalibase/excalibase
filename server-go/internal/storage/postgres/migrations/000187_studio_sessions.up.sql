-- EXC-990: what the account page lists about each Studio browser session. The id is random and is the only
-- handle a route takes; the token hash never leaves the server. Network and agent are coarse on purpose:
-- a /24 (IPv4) or /48 (IPv6) and a browser-and-system label, enough to recognise a session, not to track a person.
-- old-binary-safe: a new table only this release reads or writes; a token delete by the previous binary cascades into it
CREATE TABLE IF NOT EXISTS studio_sessions (
    id         UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    token_hash TEXT        NOT NULL UNIQUE REFERENCES access_tokens(token_hash) ON DELETE CASCADE,
    user_id    TEXT        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    method     TEXT        NOT NULL CHECK (method <> ''),
    network    TEXT        NOT NULL DEFAULT '',
    agent      TEXT        NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- old-binary-safe: an index on the new table
CREATE INDEX IF NOT EXISTS idx_studio_sessions_user ON studio_sessions (user_id);

-- old-binary-safe: a backfill into the new table so sessions opened before this release can be listed and ended one by one; ones an old pod opens later are adopted when listed
INSERT INTO studio_sessions (token_hash, user_id, method, created_at)
    SELECT token_hash, user_id, COALESCE(NULLIF(name, ''), 'session'), COALESCE(created_at, now()) FROM access_tokens WHERE scopes = 'session'
    ON CONFLICT (token_hash) DO NOTHING;
