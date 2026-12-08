-- EXC-976: the store moves a person between "has an org_members row" and "holds attachments only" in one
-- transaction. It sets excalibase.iam_row_move for that transaction only, so the INSERT of the row does not clear
-- the attachments being kept. Nothing else sets it; the previous binary never does, so it behaves as before.
-- old-binary-safe: same function as 000177 plus one test of a transaction-local setting the previous binary never sets
CREATE OR REPLACE FUNCTION iam_mirror_org_member() RETURNS TRIGGER AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        DELETE FROM iam_attachments WHERE org_id = OLD.org_id AND user_id = OLD.user_id;
        RETURN NULL;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        DELETE FROM iam_attachments WHERE org_id = OLD.org_id AND user_id = OLD.user_id AND source = 'mirror';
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
