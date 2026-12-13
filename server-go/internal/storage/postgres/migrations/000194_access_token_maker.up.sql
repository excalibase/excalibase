-- EXC-988: a token made for another account records who made it, so the undo of that person's change of
-- address takes the token too. Rows made before this release, and a person's own tokens, stay NULL.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on access_tokens
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a nullable column with no default; the previous binary neither reads nor writes it
ALTER TABLE access_tokens ADD COLUMN IF NOT EXISTS created_by TEXT;
