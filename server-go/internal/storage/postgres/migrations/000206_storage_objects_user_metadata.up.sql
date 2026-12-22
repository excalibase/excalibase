-- EXC-1106: the x-amz-meta-* headers of an S3 put, kept with the object and returned on GET and HEAD.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a write on this table
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a column with a constant default; the previous binary neither reads nor writes it, and its inserts take the default
ALTER TABLE storage_objects ADD COLUMN IF NOT EXISTS user_metadata JSONB NOT NULL DEFAULT '{}'::jsonb;
