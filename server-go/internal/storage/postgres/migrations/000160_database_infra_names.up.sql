-- EXC-947 (EXC-764 P8a): the names of a database's infrastructure objects are stored per
-- database. A CNPG cluster cannot be renamed, so a database whose public id changes keeps the
-- names it was built with. Legacy rows are backfilled with exactly today's derivation (the
-- project id); a trigger fills them for an older binary that inserts without them.
ALTER TABLE database_instances ADD COLUMN cluster_name TEXT NULL;
ALTER TABLE database_instances ADD COLUMN vault_key TEXT NULL;
ALTER TABLE database_instances ADD COLUMN cdc_key TEXT NULL;
ALTER TABLE database_instances ADD COLUMN backup_prefix TEXT NULL;
ALTER TABLE database_instances ADD COLUMN secret_prefix TEXT NULL;
ALTER TABLE database_instances ADD COLUMN host_label TEXT NULL;

-- old-binary-safe: backfill of the new columns only, every name equals the project id as today
UPDATE database_instances SET
    cluster_name = project_id, vault_key = project_id, cdc_key = project_id,
    backup_prefix = project_id, secret_prefix = project_id, host_label = project_id
WHERE cluster_name IS NULL;

-- old-binary-safe: fills only the new columns of the row being inserted
CREATE OR REPLACE FUNCTION dbi_fill_infra_names() RETURNS TRIGGER AS $$
BEGIN
    NEW.cluster_name := COALESCE(NEW.cluster_name, NEW.project_id);
    NEW.vault_key := COALESCE(NEW.vault_key, NEW.project_id);
    NEW.cdc_key := COALESCE(NEW.cdc_key, NEW.project_id);
    NEW.backup_prefix := COALESCE(NEW.backup_prefix, NEW.project_id);
    NEW.secret_prefix := COALESCE(NEW.secret_prefix, NEW.project_id);
    NEW.host_label := COALESCE(NEW.host_label, NEW.project_id);
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: a BEFORE INSERT trigger that only sets the new columns and never fails a write
CREATE TRIGGER dbi_fill_infra_names BEFORE INSERT ON database_instances
    FOR EACH ROW EXECUTE FUNCTION dbi_fill_infra_names();
