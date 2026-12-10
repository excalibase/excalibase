SET LOCAL lock_timeout = '10s';
DROP TRIGGER IF EXISTS service_account_keys_maker_gone ON service_account_keys;
DROP FUNCTION IF EXISTS service_account_key_maker_gone();
