-- A bulk grant waiting on the credit terms used to open an empty credit account, which reads as credit used
-- up. An account that holds nothing and never had a non-zero entry was never given credit: remove it.
-- Its meter watermark goes first, so a later grant is metered from its own start.
-- contract-step: deletes empty rows only; the old release reads a missing account as never given credit
WITH never_funded AS (
    SELECT a.org_id FROM credit_accounts a
    WHERE a.balance_micros = 0
      AND NOT EXISTS (SELECT 1 FROM credit_entries e WHERE e.org_id = a.org_id AND e.amount_micros <> 0)
), watermarks AS (
    DELETE FROM credit_meter_watermarks w USING never_funded n WHERE w.org_id = n.org_id
)
DELETE FROM credit_accounts a USING never_funded n WHERE a.org_id = n.org_id AND a.balance_micros = 0;

-- contract-step: floor 1 leaves the floor as it is; no release is shut out by this file
INSERT INTO schema_compat (min_binary_migration) VALUES (1)
  ON CONFLICT (id) DO UPDATE SET min_binary_migration =
  GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration);
