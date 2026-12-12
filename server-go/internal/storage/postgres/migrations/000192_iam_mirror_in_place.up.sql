-- A role change between two known roles rewrites the person's mirror row instead of deleting it and writing a
-- new one. The delete fired the commit-time key check of 000188, which takes the person's advisory lock after this
-- transaction already holds the member row; the store takes them the other way round, so a demotion that committed
-- while a store write waited on the member row deadlocked. A role the mirror does not know still deletes the row.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on org_members
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: same function as 000178 except that an update keeps the mirror row when the new role has a policy; touches only the new table
CREATE OR REPLACE FUNCTION iam_mirror_org_member() RETURNS TRIGGER AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        DELETE FROM iam_attachments WHERE org_id = OLD.org_id AND user_id = OLD.user_id;
        RETURN NULL;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        IF iam_managed_policy_for_role(NEW.role) IS NOT NULL THEN
            UPDATE iam_attachments SET managed_policy = iam_managed_policy_for_role(NEW.role)
                WHERE org_id = OLD.org_id AND user_id = OLD.user_id AND source = 'mirror';
            IF FOUND THEN
                RETURN NULL;
            END IF;
        ELSE
            DELETE FROM iam_attachments WHERE org_id = OLD.org_id AND user_id = OLD.user_id AND source = 'mirror';
        END IF;
    ELSIF COALESCE(current_setting('excalibase.iam_row_move', true), '') <> 'on' THEN
        -- Leftovers of a person removed by a path that missed the trigger must not sit beside a new role.
        DELETE FROM iam_attachments WHERE org_id = NEW.org_id AND user_id = NEW.user_id;
    END IF;
    IF iam_managed_policy_for_role(NEW.role) IS NOT NULL THEN
        INSERT INTO iam_attachments (org_id, user_id, managed_policy, scope, source)
        VALUES (NEW.org_id, NEW.user_id, iam_managed_policy_for_role(NEW.role), '*', 'mirror')
        ON CONFLICT DO NOTHING;
    END IF;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;
