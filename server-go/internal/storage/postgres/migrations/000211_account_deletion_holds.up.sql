-- EXC-1134. link_owed: a lifted suspension owes the holder a new cancel link; the old one works until it is sent.
-- customer_requested: staff took over a deletion the holder had asked for; requested_at stays the holder's.
ALTER TABLE account_deletions ADD COLUMN IF NOT EXISTS link_owed BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE account_deletions ADD COLUMN IF NOT EXISTS customer_requested BOOLEAN NOT NULL DEFAULT false;

-- Day 20 of the customer's request, for the copies a teardown of that org keeps: NULL when no deletion the
-- customer asked for is pending, and LEAST passes over a NULL. 20 days is accountdelete.PersonalDataDeadline.
CREATE OR REPLACE FUNCTION account_deletion_deadline(org TEXT) RETURNS TIMESTAMPTZ LANGUAGE sql STABLE AS $$
    SELECT min(d.requested_at) + interval '20 days' FROM account_deletions d JOIN orgs o ON o.owner_id = d.user_id
    WHERE o.id = org AND d.status = 'pending' AND (d.requested_by = 'self' OR d.customer_requested)
$$;
