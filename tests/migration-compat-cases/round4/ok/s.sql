-- contract-step: floor is meaningless here
DROP TABLE orgs;
-- contract-step: raise the compat floor now
INSERT INTO schema_compat (min_binary_migration) VALUES (1) ON CONFLICT (id) DO UPDATE SET min_binary_migration = GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration);