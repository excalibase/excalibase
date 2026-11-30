-- Migration history lived on the provisioning pod's /data volume; now every replica shares it.
-- Expand-only: one new table, nothing existing changes. Old pods keep writing the files;
-- new pods read both for one release and import the files at boot.
--
-- One row per applied or failed tenant migration. The id sorts in application order.
CREATE TABLE IF NOT EXISTS migration_history_records (
    project_id TEXT  NOT NULL,
    id         TEXT  NOT NULL,
    record     JSONB NOT NULL,
    PRIMARY KEY (project_id, id)
);
