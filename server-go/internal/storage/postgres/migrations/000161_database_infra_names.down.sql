DROP TRIGGER IF EXISTS dbi_fill_infra_names ON database_instances;
DROP FUNCTION IF EXISTS dbi_fill_infra_names();
ALTER TABLE database_instances DROP COLUMN host_label;
ALTER TABLE database_instances DROP COLUMN secret_prefix;
ALTER TABLE database_instances DROP COLUMN backup_prefix;
ALTER TABLE database_instances DROP COLUMN cdc_key;
ALTER TABLE database_instances DROP COLUMN vault_key;
ALTER TABLE database_instances DROP COLUMN cluster_name;
