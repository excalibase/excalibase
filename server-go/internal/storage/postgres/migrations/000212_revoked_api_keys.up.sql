-- EXC-1221. API keys revoked recently enough that a token they made may still be alive. A row refuses the
-- tokens of that key issued before revoked_at; rows older than the longest token are swept. The previous
-- release neither reads nor writes this table.
CREATE TABLE IF NOT EXISTS revoked_api_keys (
    project_id TEXT        NOT NULL,
    key_id     BIGINT      NOT NULL,
    revoked_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (project_id, key_id)
);
CREATE INDEX IF NOT EXISTS idx_revoked_api_keys_revoked_at ON revoked_api_keys (revoked_at);
