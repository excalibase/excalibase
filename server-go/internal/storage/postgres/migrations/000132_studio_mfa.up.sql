-- Studio two-step sign-in (EXC-14). The TOTP secret is not here: it is sealed in the vault.
-- enrolled_at is NULL while the account has only started enrolling, so a half-finished
-- set-up never makes the second step mandatory.
CREATE TABLE IF NOT EXISTS studio_mfa (
    user_id      TEXT        PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    enrolled_at  TIMESTAMPTZ,
    last_step    BIGINT      NOT NULL DEFAULT 0,
    failures     INT         NOT NULL DEFAULT 0,
    locked_until TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Only the hash of each recovery code is kept.
CREATE TABLE IF NOT EXISTS studio_mfa_recovery_codes (
    user_id   TEXT        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_hash TEXT        NOT NULL,
    used_at   TIMESTAMPTZ,
    PRIMARY KEY (user_id, code_hash)
);

-- The interim token between the password and the code: hashed, short-lived, spent once.
CREATE TABLE IF NOT EXISTS studio_mfa_challenges (
    token_hash  TEXT        PRIMARY KEY,
    user_id     TEXT        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at  TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ,
    attempts    INT         NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_studio_mfa_challenges_expires ON studio_mfa_challenges (expires_at);
