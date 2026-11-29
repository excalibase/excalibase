-- The oldest binary that may run on this schema, as a migration number. A contract migration
-- (one the previous release cannot run against) raises it to its own number; a binary whose
-- newest known migration is below it refuses to start instead of failing on a missing column.
-- No row means no floor. See OPERATOR.md 7.1.
CREATE TABLE IF NOT EXISTS schema_compat (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    min_binary_migration integer NOT NULL DEFAULT 0
);
