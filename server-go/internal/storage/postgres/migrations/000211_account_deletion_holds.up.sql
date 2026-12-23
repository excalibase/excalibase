-- EXC-1134. link_owed: a lifted suspension owes the holder a new cancel link; the old one works until it is sent.
-- customer_requested: staff took over a deletion the holder had asked for; requested_at stays the holder's.
ALTER TABLE account_deletions ADD COLUMN IF NOT EXISTS link_owed BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE account_deletions ADD COLUMN IF NOT EXISTS customer_requested BOOLEAN NOT NULL DEFAULT false;

-- Day 20 of the customer's request, for the copies a teardown of that org keeps: NULL when no deletion the
-- customer asked for is pending, and LEAST passes over a NULL. 20 days is accountdelete.PersonalDataDeadline.
-- old-binary-safe: a new function; the old release never calls it and reads no table differently
CREATE OR REPLACE FUNCTION account_deletion_deadline(org TEXT) RETURNS TIMESTAMPTZ LANGUAGE sql STABLE AS $$
    SELECT min(d.requested_at) + interval '20 days' FROM account_deletions d JOIN orgs o ON o.owner_id = d.user_id
    WHERE o.id = org AND d.status = 'pending' AND (d.requested_by = 'self' OR d.customer_requested)
        -- An organisation with anyone else in it is not the account's to end early: its copies keep their 13 days.
        AND NOT EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = o.id AND m.user_id <> o.owner_id)
        AND NOT EXISTS (SELECT 1 FROM project_members pm WHERE pm.org_id = o.id AND pm.user_id <> o.owner_id)
$$;
