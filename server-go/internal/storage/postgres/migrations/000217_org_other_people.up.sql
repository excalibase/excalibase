-- EXC-1312. Who besides its accountable owner uses an organization: a member row, or a policy held in it.
-- A project_members row gives no access by itself, so it does not count.
-- old-binary-safe: a new function; the old release never calls it
CREATE OR REPLACE FUNCTION org_other_people(org TEXT, owner TEXT) RETURNS SETOF TEXT LANGUAGE sql STABLE AS $$
    SELECT m.user_id FROM org_members m WHERE m.org_id = org AND m.user_id <> owner
    UNION
    SELECT a.user_id FROM iam_attachments a WHERE a.org_id = org AND a.user_id <> owner
$$;

-- old-binary-safe: same signature; only which organizations count as used by somebody else changes
CREATE OR REPLACE FUNCTION account_deletion_deadline(org TEXT) RETURNS TIMESTAMPTZ LANGUAGE sql STABLE AS $$
    SELECT min(d.requested_at) + interval '20 days' FROM account_deletions d JOIN orgs o ON o.owner_id = d.user_id
    WHERE o.id = org AND d.status = 'pending' AND (d.requested_by = 'self' OR d.customer_requested)
        -- An organisation with anyone else in it is not the account's to end early: its copies keep their 13 days.
        AND NOT EXISTS (SELECT 1 FROM org_other_people(o.id, o.owner_id))
$$;
