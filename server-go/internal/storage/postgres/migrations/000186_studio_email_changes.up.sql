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

-- old-binary-safe: a new column with a constant default; the old release neither reads nor writes it
ALTER TABLE users ADD COLUMN IF NOT EXISTS credential_generation BIGINT NOT NULL DEFAULT 0;

-- old-binary-safe: a new table only this release writes; an undo removes the memberships these invites made
CREATE TABLE IF NOT EXISTS org_invite_acceptances (
    id BIGSERIAL PRIMARY KEY,
    org_id TEXT NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    invited_by TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    invited_at TIMESTAMPTZ NOT NULL,
    accepted_at TIMESTAMPTZ NOT NULL
);

-- old-binary-safe: an index on the new table, for the undo's lookup by inviter
CREATE INDEX IF NOT EXISTS idx_org_invite_acceptances_inviter ON org_invite_acceptances (invited_by, invited_at);

-- old-binary-safe: a new table only this release writes; the auth service keeps the keys, this keeps who made them
CREATE TABLE IF NOT EXISTS sdk_keys_made (
    project_id TEXT NOT NULL,
    org_slug TEXT NOT NULL,
    key_id BIGINT NOT NULL,
    -- A user id, or a service account's actor name: an undo follows keys made by accounts the mover keyed.
    created_by TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, key_id)
);

-- old-binary-safe: an index on the new table, for the undo's lookup by maker
CREATE INDEX IF NOT EXISTS idx_sdk_keys_made_creator ON sdk_keys_made (created_by);
