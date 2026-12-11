-- EXC-988: a Studio account's changes of address. Only hashes of the confirm and undo links are kept.
-- old-binary-safe: a new table only this release reads or writes
CREATE TABLE IF NOT EXISTS studio_email_changes (
    id BIGSERIAL PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    old_email TEXT NOT NULL,
    new_email TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    revert_hash TEXT UNIQUE,
    requested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL,
    confirmed_at TIMESTAMPTZ,
    revert_expires_at TIMESTAMPTZ,
    reverted_at TIMESTAMPTZ
);

-- old-binary-safe: an index on the new table; one unconfirmed change per account
CREATE UNIQUE INDEX IF NOT EXISTS idx_studio_email_changes_open ON studio_email_changes (user_id) WHERE confirmed_at IS NULL;
