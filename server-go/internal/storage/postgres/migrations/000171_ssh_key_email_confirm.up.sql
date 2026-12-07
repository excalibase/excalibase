-- EXC-966: three additive pieces for adding an SSH key without a password.

-- Accounts made by a provider sign-in, or whose password was discarded, hold
-- no password anyone knows. The mark says so explicitly; setting a password
-- removes it. An account with no row is asked for its password.
CREATE TABLE IF NOT EXISTS studio_passwordless_users (
    user_id   TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    marked_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- A key such an account proved it holds, waiting for the mailed link. It is
-- not in ssh_keys, so it can never authenticate and holds no fingerprint
-- against anyone. Only a hash of the link's token is kept.
CREATE TABLE IF NOT EXISTS ssh_key_pending (
    token_hash         TEXT PRIMARY KEY,
    key_id             TEXT NOT NULL,
    user_id            TEXT NOT NULL,
    name               TEXT NOT NULL,
    algorithm          TEXT NOT NULL,
    public_key         TEXT NOT NULL,
    fingerprint_sha256 TEXT NOT NULL,
    key_expires_at     TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL,
    confirm_by         TIMESTAMPTZ NOT NULL,
    consumed_at        TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_ssh_key_pending_created ON ssh_key_pending (created_at);

-- Which expiry reminders a key has had: 0 none, 1 the 14-day one, 2 the 3-day one.
ALTER TABLE ssh_keys ADD COLUMN IF NOT EXISTS expiry_reminder_stage SMALLINT NOT NULL DEFAULT 0;
