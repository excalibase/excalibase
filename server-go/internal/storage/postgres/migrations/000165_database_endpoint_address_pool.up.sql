-- Which public address a project's database Services sit on (EXC-921).
-- Every project is on the default pool; a platform admin moves a database
-- under attack to the quarantine pool, so a flood against it is mitigated on
-- an address no other tenant shares. Read from the project's postgres row.
-- No CHECK: the store refuses unknown pools (expand-only, OPERATOR.md 7.1).
ALTER TABLE database_endpoints
    ADD COLUMN IF NOT EXISTS address_pool TEXT NOT NULL DEFAULT 'default';
