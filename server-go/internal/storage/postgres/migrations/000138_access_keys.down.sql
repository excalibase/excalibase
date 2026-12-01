-- Roll the code back before this: a release that mints access keys would lose their halves.
-- Keys cannot be honoured without their columns, and an older release would list them as tokens.
DELETE FROM access_tokens WHERE key_id IS NOT NULL;
DROP INDEX IF EXISTS idx_access_tokens_key_id;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS policy_ref;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS revoked_at;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS status;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS hash_alg;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS secret_hash;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS key_id;
