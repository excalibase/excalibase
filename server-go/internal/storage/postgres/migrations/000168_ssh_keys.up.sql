-- EXC-966: public keys users register for the SSH bastion. No foreign key to
-- users on purpose: audit must survive an account's deletion, so a sweeper
-- revokes the keys of deleted users instead of a cascade removing the rows.
-- Only public data is stored; a private key is never received.
CREATE TABLE IF NOT EXISTS ssh_keys (
    id                 TEXT PRIMARY KEY,
    user_id            TEXT NOT NULL,
    name               TEXT NOT NULL,
    algorithm          TEXT NOT NULL,
    public_key         TEXT NOT NULL,
    fingerprint_sha256 TEXT NOT NULL,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at         TIMESTAMPTZ,
    revoked_at         TIMESTAMPTZ,
    last_used_at       TIMESTAMPTZ,
    last_used_ip       TEXT
);

-- An active key resolves to one user; a revoked key can be added again.
CREATE UNIQUE INDEX IF NOT EXISTS idx_ssh_keys_active_fingerprint ON ssh_keys (fingerprint_sha256) WHERE revoked_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_ssh_keys_user ON ssh_keys (user_id, created_at);
