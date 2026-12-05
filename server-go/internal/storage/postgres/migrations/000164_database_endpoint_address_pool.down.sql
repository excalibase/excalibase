ALTER TABLE database_endpoints
    DROP CONSTRAINT IF EXISTS database_endpoints_address_pool_known;
ALTER TABLE database_endpoints
    DROP COLUMN IF EXISTS address_pool;
