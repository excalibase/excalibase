-- Confirmation tokens of the destructive MCP tools (EXC-914). They were kept in
-- one process's memory, so with two replicas a token minted on one failed on the
-- other. Only the token's SHA-256 is stored. A row is deleted when it is spent
-- (DELETE ... RETURNING makes that atomic) and when it expires.
--
-- A new table nothing else reads, so a release that predates it runs unchanged.
CREATE TABLE IF NOT EXISTS mcp_confirmations (
    token_hash BYTEA PRIMARY KEY,
    user_id    TEXT NOT NULL,
    session    TEXT NOT NULL,
    tool       TEXT NOT NULL,
    project_id TEXT NOT NULL,
    target_id  TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_mcp_confirmations_user ON mcp_confirmations (user_id);
CREATE INDEX IF NOT EXISTS idx_mcp_confirmations_expires ON mcp_confirmations (expires_at);
