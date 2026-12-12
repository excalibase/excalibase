DROP TABLE IF EXISTS undo_listed_changes;
DROP TABLE IF EXISTS access_changes_made;
DROP TABLE IF EXISTS sdk_keys_made;
DROP TABLE IF EXISTS member_grants;
ALTER TABLE users DROP COLUMN IF EXISTS credential_generation;
DROP TABLE IF EXISTS studio_email_changes;
