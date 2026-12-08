-- EXC-976 (EXC-444 phase 4): custom policies, attachments, and a trigger that mirrors org_members.role into
-- attachments. Nothing reads these tables for a decision yet. org_members.role stays the source of truth;
-- the start-up reconcile backfills the mirror, so this file copies no rows. Managed policies live in code and
-- have no rows. Service-account principals, keys and the row-move marker belong to later phases.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on org_members
SET LOCAL lock_timeout = '10s';

CREATE TABLE IF NOT EXISTS iam_policies (
    id         TEXT PRIMARY KEY CHECK (id LIKE 'pol-%'),
    org_id     TEXT NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    name       TEXT NOT NULL CHECK (name <> ''),
    document   JSONB NOT NULL CHECK (octet_length(document::text) <= 16384),
    version    INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    has_deny   BOOLEAN NOT NULL,
    created_by TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (org_id, name),
    UNIQUE (id, org_id)
);

-- A managed attachment names a built-in policy; a custom one names a row of the same org. Exactly one of the two.
CREATE TABLE IF NOT EXISTS iam_attachments (
    id               BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    org_id           TEXT NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    user_id          TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    managed_policy   TEXT,
    custom_policy_id TEXT,
    scope            TEXT NOT NULL DEFAULT '*' CHECK (scope = '*' OR scope LIKE 'project/%'),
    source           TEXT NOT NULL DEFAULT 'iam' CHECK (source IN ('mirror', 'iam')),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (custom_policy_id, org_id) REFERENCES iam_policies (id, org_id) ON DELETE CASCADE,
    CHECK ((managed_policy IS NULL) <> (custom_policy_id IS NULL)),
    CHECK (source <> 'mirror' OR (managed_policy IS NOT NULL AND scope = '*'))
);

-- old-binary-safe: an index on the new table; mirror rows have their own index below, so a mirror row never clashes with an iam row
CREATE UNIQUE INDEX IF NOT EXISTS iam_attachments_one_per_policy
    ON iam_attachments (org_id, user_id, COALESCE(managed_policy, custom_policy_id), scope) WHERE source = 'iam';
-- old-binary-safe: an index on the new table; a person has one mirror row per org
CREATE UNIQUE INDEX IF NOT EXISTS iam_attachments_one_mirror
    ON iam_attachments (org_id, user_id) WHERE source = 'mirror';
CREATE INDEX IF NOT EXISTS iam_attachments_user ON iam_attachments (user_id);
CREATE INDEX IF NOT EXISTS iam_attachments_custom_policy ON iam_attachments (custom_policy_id, org_id);

-- old-binary-safe: a pure function only the new triggers and the reconcile call; an unknown role maps to NULL, which grants nothing
CREATE OR REPLACE FUNCTION iam_managed_policy_for_role(member_role TEXT) RETURNS TEXT AS $$
    SELECT CASE member_role
        WHEN 'viewer' THEN 'ViewerAccess'
        WHEN 'developer' THEN 'DeveloperAccess'
        WHEN 'admin' THEN 'AdminAccess'
        WHEN 'owner' THEN 'OwnerAccess'
    END
$$ LANGUAGE sql IMMUTABLE;

-- The function never raises: a role it does not know writes no mirror row, and a clash on the mirror
-- row is left to the reconcile, so a membership write that works today cannot fail here.
-- old-binary-safe: runs inside the membership write and touches only the new table
CREATE OR REPLACE FUNCTION iam_mirror_org_member() RETURNS TRIGGER AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        DELETE FROM iam_attachments WHERE org_id = OLD.org_id AND user_id = OLD.user_id;
        RETURN NULL;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        DELETE FROM iam_attachments WHERE org_id = OLD.org_id AND user_id = OLD.user_id AND source = 'mirror';
    ELSE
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

-- CREATE TRIGGER holds a lock that keeps writes to org_members out until this file commits, so no change
-- slips past before the triggers exist.
-- old-binary-safe: an AFTER trigger writes only the new table, in the transaction of the membership write
CREATE TRIGGER org_members_mirror_insert AFTER INSERT ON org_members
    FOR EACH ROW EXECUTE FUNCTION iam_mirror_org_member();
-- old-binary-safe: fires only when the role changes
CREATE TRIGGER org_members_mirror_update AFTER UPDATE OF role ON org_members
    FOR EACH ROW WHEN (OLD.role IS DISTINCT FROM NEW.role) EXECUTE FUNCTION iam_mirror_org_member();
-- old-binary-safe: also fires for the cascades from deleting a user or an org
CREATE TRIGGER org_members_mirror_delete AFTER DELETE ON org_members
    FOR EACH ROW EXECUTE FUNCTION iam_mirror_org_member();
