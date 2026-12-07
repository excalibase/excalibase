-- EXC-966: one-time challenges a user signs to prove they hold the SSH key
-- they are adding. Only a hash of the challenge is kept. A row is spent on the
-- first attempt (consumed_at) and stays for the hour its user's budget counts.
CREATE TABLE IF NOT EXISTS ssh_key_challenges (
    challenge_hash     TEXT PRIMARY KEY,
    user_id            TEXT NOT NULL,
    fingerprint_sha256 TEXT NOT NULL,
    created_at         TIMESTAMPTZ NOT NULL,
    expires_at         TIMESTAMPTZ NOT NULL,
    consumed_at        TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_ssh_key_challenges_user ON ssh_key_challenges (user_id, created_at);
