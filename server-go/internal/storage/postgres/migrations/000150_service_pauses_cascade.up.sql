-- EXC-944: a pause row means nothing once its container is gone, and a RESTRICT key made a
-- leftover row refuse the container's deletion. The row goes with the container.
-- old-binary-safe: only the delete action changes; a delete the previous binary made that RESTRICT refused now succeeds and drops the pause rows
ALTER TABLE service_pauses DROP CONSTRAINT IF EXISTS service_pauses_container_id_fkey;
ALTER TABLE service_pauses ADD CONSTRAINT service_pauses_container_id_fkey
    FOREIGN KEY (container_id) REFERENCES projects(id) ON DELETE CASCADE;
