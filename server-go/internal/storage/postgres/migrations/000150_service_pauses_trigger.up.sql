-- EXC-944: a pause row means nothing once its container is gone, and the RESTRICT key made a
-- leftover row refuse the container's deletion. The rows go with the container, through a trigger
-- rather than a changed key, so the table the previous release uses is not altered.
-- old-binary-safe: only adds a function; a container delete the previous release made now also drops the pause rows
CREATE OR REPLACE FUNCTION delete_service_pauses_with_container() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM service_pauses WHERE container_id = OLD.id;
    RETURN OLD;
END;
$$;
-- old-binary-safe: only replaces this migration's own trigger, which runs before a container row is deleted
DROP TRIGGER IF EXISTS projects_delete_service_pauses ON projects;
-- old-binary-safe: only adds a trigger that runs before a container row is deleted
CREATE TRIGGER projects_delete_service_pauses BEFORE DELETE ON projects
    FOR EACH ROW EXECUTE FUNCTION delete_service_pauses_with_container();
