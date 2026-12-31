-- due_work takes any kind of work: the kinds are named in Go only, and a server claims just the ones it knows.
-- old-binary-safe: an older server claims only the kinds it knows.
-- contract-step: only loosens: every kind the old release writes stays allowed
ALTER TABLE due_work DROP CONSTRAINT IF EXISTS due_work_kind_check;

-- contract-step: floor 1 leaves the floor as it is; no release is shut out by this file
INSERT INTO schema_compat (min_binary_migration) VALUES (1)
  ON CONFLICT (id) DO UPDATE SET min_binary_migration =
  GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration);
