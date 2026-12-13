-- EXC-988: a credential records the root maker, the person whose session started the chain that made it, next to the
-- account that acted (created_by, unchanged), so the undo of that person's change of address takes what a token
-- they made went on to make. No foreign key: a deleted person must not stop an account from making keys.
-- Rows made before this release, and a person's own credentials made before it, stay NULL.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on these tables
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a nullable column with no default; the previous binary neither reads nor writes it
ALTER TABLE access_tokens ADD COLUMN IF NOT EXISTS root_maker TEXT;
-- old-binary-safe: a nullable column with no default; the previous binary neither reads nor writes it
ALTER TABLE service_account_keys ADD COLUMN IF NOT EXISTS root_maker TEXT;
-- old-binary-safe: a nullable column with no default; the previous binary neither reads nor writes it
ALTER TABLE storage_s3_keys ADD COLUMN IF NOT EXISTS root_maker TEXT;
-- old-binary-safe: a nullable column with no default; the previous binary neither reads nor writes it
ALTER TABLE site_deploy_tokens ADD COLUMN IF NOT EXISTS root_maker TEXT;
-- old-binary-safe: a nullable column with no default; the previous binary neither reads nor writes it
ALTER TABLE sdk_keys_made ADD COLUMN IF NOT EXISTS root_maker TEXT;
-- old-binary-safe: a nullable column with no default; the previous binary neither reads nor writes it
ALTER TABLE log_drains ADD COLUMN IF NOT EXISTS root_maker TEXT;
