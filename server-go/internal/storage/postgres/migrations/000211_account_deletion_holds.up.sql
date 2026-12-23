-- EXC-1134. link_owed: a lifted suspension owes the holder a new cancel link; the old one works until it is sent.
-- customer_requested: staff took over a deletion the holder had asked for; requested_at stays the holder's.
ALTER TABLE account_deletions ADD COLUMN IF NOT EXISTS link_owed BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE account_deletions ADD COLUMN IF NOT EXISTS customer_requested BOOLEAN NOT NULL DEFAULT false;
