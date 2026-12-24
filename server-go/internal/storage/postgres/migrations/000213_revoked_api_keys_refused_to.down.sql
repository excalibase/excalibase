DROP INDEX IF EXISTS idx_revoked_api_keys_refused_to;
ALTER TABLE revoked_api_keys DROP COLUMN IF EXISTS tokens_refused_to;
