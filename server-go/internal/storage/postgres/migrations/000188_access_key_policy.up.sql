-- EXC-981 (EXC-444 phase 9b): an access key may carry a custom policy of one org. The key then works in that org
-- only, and only where both its owner's policies and its own allow. policy_ref is never set to NULL, so a key
-- never gets wider by losing its policy: it dies with its policy, and it is revoked when its owner leaves the org.
-- Every binary before this one writes policy_ref and policy_org_id as NULL, which nothing below refuses or touches.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on access_tokens
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a nullable column with no default; the previous binary neither reads nor writes it
ALTER TABLE access_tokens ADD COLUMN IF NOT EXISTS policy_org_id TEXT;

-- The key dies with its policy. NOT VALID first so the table is not scanned under the strong lock.
-- contract-step: a foreign key over a column pair every earlier binary leaves NULL, which MATCH SIMPLE never checks
ALTER TABLE access_tokens ADD CONSTRAINT access_tokens_policy_fk FOREIGN KEY (policy_ref, policy_org_id)
    REFERENCES iam_policies (id, org_id) ON DELETE CASCADE NOT VALID;
-- contract-step: every row has policy_org_id NULL until this release writes one, so the check passes at once
ALTER TABLE access_tokens VALIDATE CONSTRAINT access_tokens_policy_fk;
-- A policy without its org would skip the foreign key above. Not validated: no earlier binary writes policy_ref.
-- contract-step: holds only for rows written from now on; every earlier binary writes both columns NULL
ALTER TABLE access_tokens ADD CONSTRAINT access_tokens_policy_with_org
    CHECK ((policy_ref IS NULL) = (policy_org_id IS NULL)) NOT VALID;

-- contract-step: binaries from 138 on know policy_ref and never write it; the floor is already past this
INSERT INTO schema_compat (min_binary_migration) VALUES (138)
  ON CONFLICT (id) DO UPDATE SET min_binary_migration =
  GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration);

-- old-binary-safe: a partial index over rows only this release writes; serves the cascade and the 409 on delete
CREATE INDEX IF NOT EXISTS idx_access_tokens_policy ON access_tokens (policy_ref, policy_org_id) WHERE policy_ref IS NOT NULL;
-- old-binary-safe: a partial index over rows only this release writes; serves the revoke when a person leaves
CREATE INDEX IF NOT EXISTS idx_access_tokens_policy_member ON access_tokens (policy_org_id, user_id) WHERE policy_org_id IS NOT NULL;

-- old-binary-safe: a new function only the trigger below calls
CREATE OR REPLACE FUNCTION access_key_policy_fixed() RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'the policy of an access key never changes' USING ERRCODE = 'check_violation';
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: fires only when a key's policy columns change, which no binary does after the insert
CREATE TRIGGER access_tokens_policy_fixed BEFORE UPDATE OF policy_ref, policy_org_id ON access_tokens
    FOR EACH ROW WHEN (OLD.policy_ref IS DISTINCT FROM NEW.policy_ref OR OLD.policy_org_id IS DISTINCT FROM NEW.policy_org_id)
    EXECUTE FUNCTION access_key_policy_fixed();

-- A person who holds no attachment and no member row in an org has left it: their keys with that org's policy
-- are revoked in the same transaction. The check runs at commit, so a change that swaps one attachment for another,
-- or moves a person between a member row and attachments only, revokes nothing. The advisory lock is the one every
-- membership write takes per (org, user), so two removals that each leave the other's attachment cannot both pass.
-- A person or an org deleted in the transaction takes no lock: the keys go with them, and a mint or rotation that
-- holds the lock while it waits on their rows would otherwise deadlock with the delete.
-- old-binary-safe: a new function only the trigger below calls; it writes only rows that carry a key policy
CREATE OR REPLACE FUNCTION access_key_policy_member_gone() RETURNS TRIGGER AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM users WHERE id = OLD.user_id)
       OR NOT EXISTS (SELECT 1 FROM orgs WHERE id = OLD.org_id) THEN
        RETURN NULL;
    END IF;
    PERFORM pg_advisory_xact_lock(1767992688, hashtext(OLD.org_id || '/' || OLD.user_id));
    IF EXISTS (SELECT 1 FROM iam_attachments WHERE org_id = OLD.org_id AND user_id = OLD.user_id)
       OR EXISTS (SELECT 1 FROM org_members WHERE org_id = OLD.org_id AND user_id = OLD.user_id) THEN
        RETURN NULL;
    END IF;
    UPDATE access_tokens SET status = 'revoked', revoked_at = COALESCE(revoked_at, now())
        WHERE user_id = OLD.user_id AND policy_org_id = OLD.org_id AND status <> 'revoked';
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: runs at the commit of a detach or a member removal and touches only keys that carry a policy
CREATE CONSTRAINT TRIGGER iam_attachments_key_policy_member_gone AFTER DELETE ON iam_attachments
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION access_key_policy_member_gone();

-- A key with a policy is written only for a person still in that org. The lock is the one the leave above takes,
-- so a leave that commits first is seen here, and a key written first is seen by the leave's revoke.
-- old-binary-safe: a new function only the trigger below calls; it reads membership and writes nothing
CREATE OR REPLACE FUNCTION access_key_policy_member_check() RETURNS TRIGGER AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(1767992688, hashtext(NEW.policy_org_id || '/' || NEW.user_id));
    IF NOT EXISTS (SELECT 1 FROM iam_attachments WHERE org_id = NEW.policy_org_id AND user_id = NEW.user_id)
       AND NOT EXISTS (SELECT 1 FROM org_members WHERE org_id = NEW.policy_org_id AND user_id = NEW.user_id) THEN
        RAISE EXCEPTION 'the owner of the key is not in the org of its policy'
            USING ERRCODE = 'foreign_key_violation', CONSTRAINT = 'access_tokens_policy_member';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: fires only for a key with a policy, which no earlier binary writes
CREATE TRIGGER access_tokens_policy_member BEFORE INSERT ON access_tokens
    FOR EACH ROW WHEN (NEW.policy_org_id IS NOT NULL)
    EXECUTE FUNCTION access_key_policy_member_check();

-- A binary before this one rotates a key by retiring it and then writing a new key with no policy, in one
-- transaction. Retiring a key with a policy marks the transaction, and a key with no policy for the same person in
-- it is refused, so such a rotation fails instead of turning a narrowed key into its owner's full credential.
-- old-binary-safe: a new function only the trigger below calls; it sets a transaction-local mark and writes no row
CREATE OR REPLACE FUNCTION access_key_policy_retiring() RETURNS TRIGGER AS $$
BEGIN
    PERFORM set_config('excalibase.retiring_policy_key_of', OLD.user_id, true);
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: fires only when a key with a policy is retired, and only marks the transaction
CREATE TRIGGER access_tokens_policy_retiring BEFORE UPDATE OF status, expires_at, revoked_at ON access_tokens
    FOR EACH ROW WHEN (OLD.policy_ref IS NOT NULL)
    EXECUTE FUNCTION access_key_policy_retiring();

-- old-binary-safe: a new function only the trigger below calls; it reads the mark and writes nothing
CREATE OR REPLACE FUNCTION access_key_policy_kept_on_rotation() RETURNS TRIGGER AS $$
BEGIN
    IF current_setting('excalibase.retiring_policy_key_of', true) = NEW.user_id THEN
        RAISE EXCEPTION 'a key with a policy is rotated only into a key with the same policy'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'access_tokens_policy_kept';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: fails only the old rotation of a key with a policy; every other write passes untouched
CREATE TRIGGER access_tokens_policy_kept BEFORE INSERT ON access_tokens
    FOR EACH ROW WHEN (NEW.policy_ref IS NULL AND NEW.key_id IS NOT NULL)
    EXECUTE FUNCTION access_key_policy_kept_on_rotation();
