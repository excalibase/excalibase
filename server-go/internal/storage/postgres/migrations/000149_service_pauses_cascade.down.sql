ALTER TABLE service_pauses DROP CONSTRAINT IF EXISTS service_pauses_container_id_fkey;
ALTER TABLE service_pauses ADD CONSTRAINT service_pauses_container_id_fkey
    FOREIGN KEY (container_id) REFERENCES projects(id) ON DELETE RESTRICT;
