-- EXC-989: a Studio account's own deletion. The account is switched off and its credentials revoked when it is
-- asked for; the row keeps the grace period, the digest of the mailed cancel token, the projects the request
-- found live and the ones the deletion queued, so a cancel restores only those. busy_until is the lease of a
-- project being scheduled, which a cancel waits out, or of a cancel restoring, which a new request waits out;
-- busy_token and busy_since name the schedule holding it, so only that schedule ends it, and a restore stays
-- open (refusing a new request) while a schedule of the cancelled deletion may still run. restore_due keeps,
-- per project, the due date the account deletion set, so a restore never cancels one the user asked for later.
-- restored_at is when a cancel switched the account back on; with busy_since, the last schedule's claim, it bounds
-- the deletions a restore takes as the account deletion's when their schedule died before recording a date.
-- The row goes with the account.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on users
SET LOCAL lock_timeout = '10s';

CREATE TABLE IF NOT EXISTS account_deletions (
    user_id            TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    status             TEXT NOT NULL CHECK (status IN ('confirming', 'pending', 'restoring')),
    requested_by       TEXT NOT NULL,
    requested_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    due_at             TIMESTAMPTZ NOT NULL,
    cancel_hash        TEXT UNIQUE,
    confirm_hash       TEXT UNIQUE,
    scheduled_projects TEXT[] NOT NULL DEFAULT '{}',
    queued_projects    TEXT[] NOT NULL DEFAULT '{}',
    busy_until         TIMESTAMPTZ,
    busy_token         TEXT,
    busy_since         TIMESTAMPTZ,
    restore_due        JSONB NOT NULL DEFAULT '{}',
    restored_at        TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_account_deletions_due ON account_deletions (due_at) WHERE status = 'pending';

-- ssh_keys has no foreign key to users, so a deleted account's keys outlived it. The tunnel audit copies the
-- fingerprint and address it needs, so the keys can go with the account. A trigger rather than a foreign key:
-- a new constraint would raise the compatibility floor, and the previous binary runs fine with this.
-- old-binary-safe: a new function only the trigger below calls
CREATE OR REPLACE FUNCTION delete_ssh_keys_of_deleted_user() RETURNS TRIGGER AS $$
BEGIN
    DELETE FROM ssh_keys WHERE user_id = OLD.id;
    DELETE FROM ssh_key_pending WHERE user_id = OLD.id;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: drops only the trigger this file creates again just below
DROP TRIGGER IF EXISTS users_delete_ssh_keys ON users;
-- old-binary-safe: fires only on a user delete, which the previous binary's admin delete wants to clean up too
CREATE TRIGGER users_delete_ssh_keys AFTER DELETE ON users
    FOR EACH ROW EXECUTE FUNCTION delete_ssh_keys_of_deleted_user();

-- The keys of accounts deleted before this migration: already revoked by the key sweep, now removed.
-- old-binary-safe: a backfill that removes only rows whose account is gone; the previous binary never reads them
DO $$
BEGIN
    DELETE FROM ssh_keys WHERE user_id NOT IN (SELECT id FROM users);
    DELETE FROM ssh_key_pending WHERE user_id NOT IN (SELECT id FROM users);
END;
$$;
