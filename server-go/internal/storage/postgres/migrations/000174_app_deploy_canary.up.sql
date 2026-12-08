-- A canary deploy (EXC-919) is "canary" while its copies take a share of the traffic, and "aborted" once removed
-- without serving it all; both are distinct from succeeded and failed.
-- contract-step: widens the allowed statuses; every status the previous release writes stays allowed
ALTER TABLE app_deploys DROP CONSTRAINT IF EXISTS app_deploys_status_known;
-- contract-step: widens the allowed statuses; every status the previous release writes stays allowed
ALTER TABLE app_deploys ADD CONSTRAINT app_deploys_status_known
    CHECK (status IN ('pending', 'rolling', 'succeeded', 'failed', 'superseded', 'canary', 'aborted'));
-- contract-step: the floor stays where 000158 put it, the previous release runs on this schema
INSERT INTO schema_compat (min_binary_migration) VALUES (158)
  ON CONFLICT (id) DO UPDATE SET min_binary_migration =
  GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration);
