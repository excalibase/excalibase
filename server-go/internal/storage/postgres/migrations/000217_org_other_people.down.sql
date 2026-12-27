-- old-binary-safe: back to the body of migration 000211
CREATE OR REPLACE FUNCTION account_deletion_deadline(org TEXT) RETURNS TIMESTAMPTZ LANGUAGE sql STABLE AS $$
    SELECT min(d.requested_at) + interval '20 days' FROM account_deletions d JOIN orgs o ON o.owner_id = d.user_id
    WHERE o.id = org AND d.status = 'pending' AND (d.requested_by = 'self' OR d.customer_requested)
        -- An organisation with anyone else in it is not the account's to end early: its copies keep their 13 days.
        AND NOT EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = o.id AND m.user_id <> o.owner_id)
        AND NOT EXISTS (SELECT 1 FROM project_members pm WHERE pm.org_id = o.id AND pm.user_id <> o.owner_id)
$$;
DROP FUNCTION IF EXISTS org_other_people(TEXT, TEXT);
