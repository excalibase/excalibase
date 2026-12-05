-- Which public address a project's database Services sit on (EXC-921).
-- Every project is on the default pool; a platform admin moves a database
-- under attack to the quarantine pool, so a flood against it is mitigated on
-- an address no other tenant shares. Read from the project's postgres row.
ALTER TABLE database_endpoints
    ADD COLUMN IF NOT EXISTS address_pool TEXT NOT NULL DEFAULT 'default';

ALTER TABLE database_endpoints
    DROP CONSTRAINT IF EXISTS database_endpoints_address_pool_known;
ALTER TABLE database_endpoints
    ADD CONSTRAINT database_endpoints_address_pool_known CHECK (address_pool IN ('default', 'quarantine'));
