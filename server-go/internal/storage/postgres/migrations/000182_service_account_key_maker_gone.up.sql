-- EXC-980: a key acts with at most what its maker holds. When the maker's user row is deleted the foreign key
-- sets created_by to NULL and nobody is left to judge the key by, so the key is revoked in that same update.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on service_account_keys
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a new function on a table only this release writes; the previous binary never reads it
CREATE OR REPLACE FUNCTION service_account_key_maker_gone() RETURNS TRIGGER AS $$
BEGIN
    NEW.status := 'revoked';
    NEW.revoked_at := COALESCE(NEW.revoked_at, now());
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: a trigger on a table only this release writes
DROP TRIGGER IF EXISTS service_account_keys_maker_gone ON service_account_keys;
-- old-binary-safe: fires only when a user delete nulls created_by; the previous binary never writes that column after insert
CREATE TRIGGER service_account_keys_maker_gone BEFORE UPDATE OF created_by ON service_account_keys
    FOR EACH ROW WHEN (OLD.created_by IS NOT NULL AND NEW.created_by IS NULL)
    EXECUTE FUNCTION service_account_key_maker_gone();
