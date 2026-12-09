-- EXC-977 (EXC-444 phase 5): a service account can hold policies. They live in their own table, not in
-- iam_attachments: that table's user_id is a NOT NULL foreign key to users, and making it nullable or adding a
-- check to it is a contract step the previous release cannot run against. A separate table leaves every row, the
-- org_members mirror trigger, the start-up reconcile and every query of the previous release untouched, and an
-- attachment belongs to exactly one principal because each table names only one kind. Nothing reads or writes
-- this table yet: no route, no request middleware.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on service_accounts or iam_policies
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: lets an attachment name the account and its org together, so an attachment cannot sit in another org than its account; service_accounts is new and unread by the previous release
CREATE UNIQUE INDEX IF NOT EXISTS service_accounts_id_org ON service_accounts (id, org_id);

-- The policy foreign key refuses a delete (no action, checked at the end of the statement, so deleting an org
-- still cascades) instead of cascading: the previous release's policy delete does not know these holders and a
-- silent cascade could drop a deny.
-- old-binary-safe: a new table; the previous release never reads it, and deleting an org or an account cascades its rows
CREATE TABLE IF NOT EXISTS iam_service_account_attachments (
    id                 BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    org_id             TEXT NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    service_account_id TEXT NOT NULL,
    managed_policy     TEXT,
    custom_policy_id   TEXT,
    scope              TEXT NOT NULL DEFAULT '*' CHECK (scope = '*' OR scope LIKE 'project/%'),
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (service_account_id, org_id) REFERENCES service_accounts (id, org_id) ON DELETE CASCADE,
    FOREIGN KEY (custom_policy_id, org_id) REFERENCES iam_policies (id, org_id),
    CHECK ((managed_policy IS NULL) <> (custom_policy_id IS NULL))
);

-- old-binary-safe: an index on the new table; one attachment of a policy and scope per account
CREATE UNIQUE INDEX IF NOT EXISTS iam_service_account_attachments_one_per_policy
    ON iam_service_account_attachments (org_id, service_account_id, COALESCE(managed_policy, custom_policy_id), scope);
-- old-binary-safe: an index on the new table; the policy delete and edit look up holders by policy
CREATE INDEX IF NOT EXISTS iam_service_account_attachments_policy
    ON iam_service_account_attachments (custom_policy_id, org_id);

-- The previous release edits a policy without knowing its service account holders, so it would skip the
-- owner-level check on them. It never sets the marker, so its edit of a held policy fails; the store sets it
-- for the length of its own edit, after it has judged every holder.
-- old-binary-safe: runs only when a policy document changes, reads the new table, and raises only for a policy a service account holds
CREATE OR REPLACE FUNCTION iam_guard_held_policy_edit() RETURNS TRIGGER AS $$
BEGIN
    IF COALESCE(current_setting('excalibase.iam_policy_edit', true), '') <> 'on' AND EXISTS (
        SELECT 1 FROM iam_service_account_attachments WHERE custom_policy_id = NEW.id AND org_id = NEW.org_id) THEN
        RAISE EXCEPTION 'a service account holds this policy; edit it through the IAM store';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: fires only when the document changes; before that the previous release's edit is unchanged
CREATE TRIGGER iam_policies_guard_held_edit BEFORE UPDATE OF document ON iam_policies
    FOR EACH ROW WHEN (OLD.document IS DISTINCT FROM NEW.document) EXECUTE FUNCTION iam_guard_held_policy_edit();
