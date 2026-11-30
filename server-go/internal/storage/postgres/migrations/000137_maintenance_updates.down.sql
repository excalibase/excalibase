DROP TABLE IF EXISTS maintenance_updates;
ALTER TABLE database_instances ALTER COLUMN auto_minor_version_upgrade SET DEFAULT FALSE;
