-- EXC-1301: ownership of an organization is not handed over for some days after the account's password,
-- address or second step changed, and an undone change of address takes back what was handed over.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on this table
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a new nullable column; the old release neither reads nor writes it
ALTER TABLE users ADD COLUMN IF NOT EXISTS security_changed_at TIMESTAMPTZ;

-- old-binary-safe: a new table only this release writes; who handed over which organization, and when
CREATE TABLE IF NOT EXISTS org_ownership_transfers (
    id BIGSERIAL PRIMARY KEY,
    org_id TEXT NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    from_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    transferred_at TIMESTAMPTZ NOT NULL
);

-- old-binary-safe: an index on the new table, for the undo's lookup by who handed over
CREATE INDEX IF NOT EXISTS idx_org_ownership_transfers_from ON org_ownership_transfers (from_user_id, transferred_at);
