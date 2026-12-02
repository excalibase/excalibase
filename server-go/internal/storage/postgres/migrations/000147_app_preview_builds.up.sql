-- Builds of pull request previews of apps (EXC-660). A preview build keeps its preview in preview_id as a site's does,
-- but the preview is now in site_previews or app_previews by the build's kind, so the one foreign key becomes a check
-- on each side and a cleanup when either kind of preview goes.
DO $$
DECLARE
    fk TEXT;
BEGIN
    FOR fk IN SELECT con.conname FROM pg_constraint con
        WHERE con.conrelid = 'site_builds'::regclass AND con.contype = 'f' AND con.confrelid = 'site_previews'::regclass
    LOOP
        EXECUTE format('ALTER TABLE site_builds DROP CONSTRAINT %I', fk);
    END LOOP;
END $$;

CREATE OR REPLACE FUNCTION site_builds_preview_exists() RETURNS trigger AS $$
BEGIN
    IF NEW.preview_id IS NULL THEN
        RETURN NEW;
    END IF;
    IF NEW.kind = 'site' AND EXISTS (SELECT 1 FROM site_previews WHERE id = NEW.preview_id) THEN
        RETURN NEW;
    END IF;
    IF NEW.kind = 'app' AND EXISTS (SELECT 1 FROM app_previews WHERE id = NEW.preview_id) THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'site_builds.preview_id names no preview of the build''s kind' USING ERRCODE = 'foreign_key_violation';
END
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS site_builds_preview_exists ON site_builds;
CREATE TRIGGER site_builds_preview_exists BEFORE INSERT OR UPDATE OF preview_id, kind ON site_builds
    FOR EACH ROW EXECUTE FUNCTION site_builds_preview_exists();

-- A preview's builds go with it, as the foreign key's cascade did for a site's.
CREATE OR REPLACE FUNCTION delete_preview_builds() RETURNS trigger AS $$
BEGIN
    DELETE FROM site_builds WHERE preview_id = OLD.id;
    RETURN OLD;
END
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS site_previews_delete_builds ON site_previews;
CREATE TRIGGER site_previews_delete_builds AFTER DELETE ON site_previews
    FOR EACH ROW EXECUTE FUNCTION delete_preview_builds();
DROP TRIGGER IF EXISTS app_previews_delete_builds ON app_previews;
CREATE TRIGGER app_previews_delete_builds AFTER DELETE ON app_previews
    FOR EACH ROW EXECUTE FUNCTION delete_preview_builds();

-- One running build per app and scope: a preview builds beside the app's own build.
DROP INDEX IF EXISTS idx_site_builds_app_one_running;
CREATE UNIQUE INDEX IF NOT EXISTS idx_site_builds_app_one_running ON site_builds(project_id, app_id, COALESCE(preview_id, ''))
    WHERE status = 'RUNNING' AND app_id IS NOT NULL;
