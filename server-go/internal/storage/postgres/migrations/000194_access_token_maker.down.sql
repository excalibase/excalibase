ALTER TABLE log_drains DROP COLUMN IF EXISTS root_maker;
ALTER TABLE sdk_keys_made DROP COLUMN IF EXISTS root_maker;
ALTER TABLE site_deploy_tokens DROP COLUMN IF EXISTS root_maker;
ALTER TABLE storage_s3_keys DROP COLUMN IF EXISTS root_maker;
ALTER TABLE service_account_keys DROP COLUMN IF EXISTS root_maker;
ALTER TABLE access_tokens DROP COLUMN IF EXISTS root_maker;
