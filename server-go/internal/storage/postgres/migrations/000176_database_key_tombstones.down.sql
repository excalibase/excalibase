DROP TRIGGER IF EXISTS dbi_remember_key_rename ON database_instances;
DROP TRIGGER IF EXISTS dbi_remember_key ON database_instances;
DROP TRIGGER IF EXISTS dbi_refuse_issued_key_rename ON database_instances;
DROP TRIGGER IF EXISTS dbi_refuse_issued_key ON database_instances;
DROP FUNCTION IF EXISTS dbi_remember_key();
DROP FUNCTION IF EXISTS dbi_refuse_issued_key();
DROP TABLE IF EXISTS database_key_tombstones;
