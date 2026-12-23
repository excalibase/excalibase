DROP TRIGGER IF EXISTS dbi_state_since ON database_instances;
DROP FUNCTION IF EXISTS database_instances_state_since();
DROP FUNCTION IF EXISTS database_instance_state(TEXT, TEXT, TEXT);
ALTER TABLE database_instances DROP COLUMN IF EXISTS state_since;
