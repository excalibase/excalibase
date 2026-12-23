DROP FUNCTION IF EXISTS account_deletion_deadline(TEXT);
ALTER TABLE account_deletions DROP COLUMN IF EXISTS link_owed;
ALTER TABLE account_deletions DROP COLUMN IF EXISTS customer_requested;
