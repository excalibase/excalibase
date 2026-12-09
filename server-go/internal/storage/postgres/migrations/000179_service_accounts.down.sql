-- Nothing reads these tables outside this release, so the down file removes both.
DROP TABLE IF EXISTS service_account_keys;
DROP TABLE IF EXISTS service_accounts;
