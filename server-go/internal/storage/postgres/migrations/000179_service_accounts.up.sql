-- EXC-977 (EXC-444 phase 5): service accounts and their keys. A service account is a machine identity owned by
-- one org and is never a users row, so it cannot sign in and the platform's own service principals cannot clash
-- with it. Nothing reaches these tables yet: no route, no request middleware. Keys use the access key hash and
-- fields, with their own key ID prefix EXSK so an ID names one table.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on orgs or users
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a new table; the previous binary never reads it, and deleting an org or a user cascades or nulls its rows
CREATE TABLE IF NOT EXISTS service_accounts (
    id          TEXT PRIMARY KEY CHECK (id LIKE 'sa-%'),
    org_id      TEXT NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    name        TEXT NOT NULL CHECK (name ~ '^[a-z][a-z0-9-]{1,39}$'),
    disabled_at TIMESTAMPTZ,
    created_by  TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (org_id, name)
);

-- old-binary-safe: a new table; keys go with their account
CREATE TABLE IF NOT EXISTS service_account_keys (
    key_id             TEXT PRIMARY KEY CHECK (key_id LIKE 'EXSK%'),
    service_account_id TEXT NOT NULL REFERENCES service_accounts(id) ON DELETE CASCADE,
    name               TEXT NOT NULL DEFAULT '',
    secret_hash        TEXT NOT NULL CHECK (secret_hash <> ''),
    hash_alg           TEXT NOT NULL CHECK (hash_alg <> ''),
    status             TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'revoked')),
    expires_at         TIMESTAMPTZ NOT NULL,
    created_by         TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used          TIMESTAMPTZ,
    revoked_at         TIMESTAMPTZ
);

-- old-binary-safe: an index on the new table
CREATE INDEX IF NOT EXISTS service_account_keys_account ON service_account_keys (service_account_id);
