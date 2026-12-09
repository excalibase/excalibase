-- A transaction-local timeout, as in the up file: DROP TRIGGER waits for a lock on org_members.
SET LOCAL lock_timeout = '10s';
DROP TRIGGER IF EXISTS org_members_iam_lock ON org_members;
DROP FUNCTION IF EXISTS iam_lock_org_member();
-- Back to the function of 000177.
CREATE OR REPLACE FUNCTION iam_mirror_org_member() RETURNS TRIGGER AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        DELETE FROM iam_attachments WHERE org_id = OLD.org_id AND user_id = OLD.user_id;
        RETURN NULL;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        DELETE FROM iam_attachments WHERE org_id = OLD.org_id AND user_id = OLD.user_id AND source = 'mirror';
    ELSE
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
