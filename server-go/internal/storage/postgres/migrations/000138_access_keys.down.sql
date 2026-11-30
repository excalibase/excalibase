-- Roll the code back before this: a release that mints access keys would lose their halves.
DROP INDEX IF EXISTS idx_access_tokens_key_id;
ALTER TABLE access_tokens DROP CONSTRAINT IF EXISTS access_tokens_key_halves_check;
ALTER TABLE access_tokens DROP CONSTRAINT IF EXISTS access_tokens_status_check;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS policy_ref;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS revoked_at;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS status;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS hash_alg;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS secret_hash;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS key_id;
