-- EXC-976: the store moves a person between "has an org_members row" and "holds attachments only" in one
-- transaction. It sets excalibase.iam_row_move for that transaction only, so the INSERT of the row does not clear
-- the attachments being kept. Nothing else sets it; the previous binary never does, so it behaves as before.
--
-- A second writer must not slip between the store's read of a person and its write. The store holds an advisory
-- lock per (org, user) while it changes that person; this trigger makes every insert of a member row, from any
-- binary, take the same lock first, so the insert and its clearing of leftovers wait for a store change in flight
-- and the store waits for an insert in flight, and each then decides on what the other committed. The key space is
-- 0x69616d70 (1767992688); the store pins it in Go.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on org_members
SET LOCAL lock_timeout = '10s';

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

-- BEFORE, so the wait comes before the row and its index entry exist and cannot sit in a cycle with the store's own insert.
-- old-binary-safe: a lock the previous binary takes without knowing it, held to the end of its own insert
CREATE OR REPLACE FUNCTION iam_lock_org_member() RETURNS TRIGGER AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(1767992688, hashtext(NEW.org_id || '/' || NEW.user_id));
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: only waits for a store change in flight; no previous-binary statement changes meaning
CREATE TRIGGER org_members_iam_lock BEFORE INSERT ON org_members
    FOR EACH ROW EXECUTE FUNCTION iam_lock_org_member();
