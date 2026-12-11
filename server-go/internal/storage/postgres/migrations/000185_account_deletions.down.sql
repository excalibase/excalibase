SET LOCAL lock_timeout = '10s';
DROP TRIGGER IF EXISTS users_delete_ssh_keys ON users;
DROP FUNCTION IF EXISTS delete_ssh_keys_of_deleted_user();
DROP TABLE IF EXISTS account_deletions;
