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
    -- Set at confirm: the request less the longest a session lives; an undo reaches back no further.
    cut_off TIMESTAMPTZ,
    revert_expires_at TIMESTAMPTZ,
    reverted_at TIMESTAMPTZ
);

-- old-binary-safe: an index on the new table; one unconfirmed change per account
CREATE UNIQUE INDEX IF NOT EXISTS idx_studio_email_changes_open ON studio_email_changes (user_id) WHERE confirmed_at IS NULL;

-- old-binary-safe: a new column with a constant default; the old release neither reads nor writes it
ALTER TABLE users ADD COLUMN IF NOT EXISTS credential_generation BIGINT NOT NULL DEFAULT 0;

-- old-binary-safe: a new table only this release writes; who gave which membership or access, and when
CREATE TABLE IF NOT EXISTS member_grants (
    id BIGSERIAL PRIMARY KEY,
    org_id TEXT NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('org_member', 'org_access', 'project_member', 'project_role')),
    project_id TEXT,
    -- What the person held before: org_access keeps their role and attachments, project_role their project role.
    previous JSONB,
    -- A user id, or a service account's actor name, as sdk_keys_made.created_by.
    granted_by TEXT NOT NULL,
    granted_at TIMESTAMPTZ NOT NULL,
    CHECK ((kind IN ('project_member', 'project_role')) = (project_id IS NOT NULL)),
    CHECK ((kind IN ('org_access', 'project_role')) = (previous IS NOT NULL))
);

-- old-binary-safe: an index on the new table, for the undo's lookup by granter
CREATE INDEX IF NOT EXISTS idx_member_grants_granter ON member_grants (granted_by, granted_at);

-- old-binary-safe: a new table only this release writes; policy edits and service-account switches, listed by an undo
CREATE TABLE IF NOT EXISTS access_changes_made (
    id BIGSERIAL PRIMARY KEY,
    org_id TEXT NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('policy_edit', 'service_account_enabled', 'service_account_disabled')),
    -- The policy or service account changed.
    subject_id TEXT NOT NULL,
    -- A user id, or a service account's actor name, as member_grants.granted_by.
    changed_by TEXT NOT NULL,
    changed_at TIMESTAMPTZ NOT NULL
);

-- old-binary-safe: an index on the new table, for the undo's lookup by who changed it
CREATE INDEX IF NOT EXISTS idx_access_changes_made_by ON access_changes_made (changed_by, changed_at);

-- old-binary-safe: a new table only this release writes; the auth service keeps the keys, this keeps who made them
CREATE TABLE IF NOT EXISTS sdk_keys_made (
    project_id TEXT NOT NULL,
    org_slug TEXT NOT NULL,
    key_id BIGINT NOT NULL,
    -- A user id, or a service account's actor name: an undo follows keys made by accounts the mover keyed.
    created_by TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- Set by an undo: the key is revoked in excalibase-auth and the row goes once that succeeds.
    revoke_pending_at TIMESTAMPTZ,
    revoke_attempts INT NOT NULL DEFAULT 0,
    revoke_next_at TIMESTAMPTZ,
    PRIMARY KEY (project_id, key_id),
    CHECK ((revoke_pending_at IS NULL) = (revoke_next_at IS NULL))
);

-- old-binary-safe: an index on the new table, for the undo's lookup by maker
CREATE INDEX IF NOT EXISTS idx_sdk_keys_made_creator ON sdk_keys_made (created_by);

-- old-binary-safe: an index on the new table, for the sweep that retries revokes auth did not take
CREATE INDEX IF NOT EXISTS idx_sdk_keys_made_revoke_due ON sdk_keys_made (revoke_next_at) WHERE revoke_pending_at IS NOT NULL;

-- old-binary-safe: a new table only this release writes; what an undo listed for review, fixed when it ran
CREATE TABLE IF NOT EXISTS undo_listed_changes (
    id BIGSERIAL PRIMARY KEY,
    email_change_id BIGINT NOT NULL REFERENCES studio_email_changes(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('member_kept', 'org_access', 'project_member', 'project_role', 'policy_edit', 'service_account_enabled', 'service_account_disabled')),
    -- Copied when the undo ran, so the list stays as it was whatever is renamed or deleted afterwards.
    org_id TEXT NOT NULL,
    org_name TEXT NOT NULL,
    subject TEXT NOT NULL,
    changed_at TIMESTAMPTZ NOT NULL
);

-- old-binary-safe: an index on the new table, for the review's pages, newest first
CREATE INDEX IF NOT EXISTS idx_undo_listed_changes_page ON undo_listed_changes (email_change_id, changed_at DESC, id DESC);
