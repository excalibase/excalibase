ALTER TABLE ssh_keys DROP COLUMN IF EXISTS expiry_reminder_stage;
DROP TABLE IF EXISTS ssh_key_pending;
DROP TABLE IF EXISTS studio_passwordless_users;
