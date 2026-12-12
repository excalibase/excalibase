DROP INDEX IF EXISTS idx_ssh_keys_change_xid;
DROP TRIGGER IF EXISTS ssh_keys_change_stamp ON ssh_keys;
DROP FUNCTION IF EXISTS ssh_keys_stamp_change();
ALTER TABLE ssh_keys DROP COLUMN IF EXISTS change_xid;
