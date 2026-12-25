-- EXC-1292. Rows are now kept for the life of a project: a restore applies them again, comparing a key's age
-- with revoked_at, which therefore stays the time of the revoke. tokens_refused_to is how far a restore refuses the
-- key's tokens. The previous release neither reads nor writes the column.
ALTER TABLE revoked_api_keys ADD COLUMN IF NOT EXISTS tokens_refused_to TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_revoked_api_keys_refused_to ON revoked_api_keys (tokens_refused_to) WHERE tokens_refused_to IS NOT NULL;
