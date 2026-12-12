SET LOCAL lock_timeout = '10s';
-- Without its policy a key would be its owner's full credential, so keys with a policy go first.
DELETE FROM access_tokens WHERE policy_ref IS NOT NULL OR policy_org_id IS NOT NULL;
DROP TRIGGER IF EXISTS access_tokens_policy_kept ON access_tokens;
DROP FUNCTION IF EXISTS access_key_policy_kept_on_rotation();
DROP TRIGGER IF EXISTS access_tokens_policy_retiring ON access_tokens;
DROP FUNCTION IF EXISTS access_key_policy_retiring();
DROP TRIGGER IF EXISTS access_tokens_policy_member ON access_tokens;
DROP FUNCTION IF EXISTS access_key_policy_member_check();
DROP TRIGGER IF EXISTS iam_attachments_key_policy_member_gone ON iam_attachments;
DROP FUNCTION IF EXISTS access_key_policy_member_gone();
DROP TRIGGER IF EXISTS access_tokens_policy_fixed ON access_tokens;
DROP FUNCTION IF EXISTS access_key_policy_fixed();
DROP INDEX IF EXISTS idx_access_tokens_policy_member;
DROP INDEX IF EXISTS idx_access_tokens_policy;
ALTER TABLE access_tokens DROP CONSTRAINT IF EXISTS access_tokens_policy_with_org;
ALTER TABLE access_tokens DROP CONSTRAINT IF EXISTS access_tokens_policy_fk;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS policy_org_id;
