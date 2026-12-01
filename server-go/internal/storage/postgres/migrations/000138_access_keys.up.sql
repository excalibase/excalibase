-- Access keys (EXC-763): a public key ID plus a secret shown once, stored as a hash.
--
-- Additive and nullable so a release that predates this keeps reading the
-- table through a rolling deploy. A legacy token row keeps key_id and
-- secret_hash NULL and status 'active'. For an access key, token_hash holds
-- the key ID, so every route that names a token by its hash names a key by
-- its public ID.
--
-- status is written only as 'active' or 'revoked', and a row has both key_id and
-- secret_hash or neither: the code keeps both rules, not a constraint, so the
-- previous release can still run against this schema.
--
-- policy_ref is the pointer EXC-444 fills with the policy that narrows the
-- key; NULL means the creator's access narrowed by scopes and project binding.
ALTER TABLE access_tokens ADD COLUMN IF NOT EXISTS key_id TEXT;
ALTER TABLE access_tokens ADD COLUMN IF NOT EXISTS secret_hash TEXT;
ALTER TABLE access_tokens ADD COLUMN IF NOT EXISTS hash_alg TEXT;
ALTER TABLE access_tokens ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'active';
ALTER TABLE access_tokens ADD COLUMN IF NOT EXISTS revoked_at TIMESTAMPTZ;
ALTER TABLE access_tokens ADD COLUMN IF NOT EXISTS policy_ref TEXT;

-- old-binary-safe: only rows with a key_id are indexed, and the previous release never writes one
CREATE UNIQUE INDEX IF NOT EXISTS idx_access_tokens_key_id ON access_tokens (key_id) WHERE key_id IS NOT NULL;
