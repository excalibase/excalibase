-- EXC-947 (EXC-764 P8b): every database gets a canonical public id starting db-, and the table
-- database_aliases resolves either spelling (the internal key and the public id) to the key with
-- one primary-key lookup. Internal keys are not rewritten. Triggers fill the new rows so an older
-- binary that inserts or deletes databases keeps the alias table right.
ALTER TABLE database_instances ADD COLUMN public_id TEXT NULL;
CREATE TABLE database_aliases (
    alias_id     TEXT PRIMARY KEY,
    database_key TEXT NOT NULL
);
CREATE INDEX database_aliases_key_idx ON database_aliases (database_key);
-- old-binary-safe: the old release never writes public_id, the trigger does, and each id is chosen unused
CREATE UNIQUE INDEX database_instances_public_id_idx ON database_instances (public_id) WHERE public_id IS NOT NULL;

-- old-binary-safe: a function only the new triggers call; it reads and writes nothing
CREATE OR REPLACE FUNCTION dbi_derived_public_id(key TEXT) RETURNS TEXT AS $$
BEGIN
    IF key LIKE 'db-%' THEN
        RETURN key;
    ELSIF key LIKE 'proj-%' THEN
        RETURN 'db-' || substr(key, 6);
    END IF;
    RETURN 'db-' || key;
END;
$$ LANGUAGE plpgsql IMMUTABLE;

-- old-binary-safe: a function only the new triggers call; a taken derivation gets a random db- id
CREATE OR REPLACE FUNCTION dbi_free_public_id(key TEXT) RETURNS TEXT AS $$
DECLARE
    candidate TEXT := dbi_derived_public_id(key);
BEGIN
    WHILE (SELECT count(*) FROM database_aliases WHERE alias_id = candidate AND database_key <> key)
          + (SELECT count(*) FROM database_instances WHERE project_id = candidate AND project_id <> key)
          + (SELECT count(*) FROM database_instances WHERE public_id = candidate AND project_id <> key) > 0 LOOP
        candidate := 'db-' || substr(md5(random()::text || clock_timestamp()::text), 1, 10);
    END LOOP;
    RETURN candidate;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: backfill of the new column and table only; keys are walked in order so a rerun gives the same ids
DO $$
DECLARE
    row_key TEXT;
    chosen  TEXT;
BEGIN
    FOR row_key IN SELECT project_id FROM database_instances WHERE public_id IS NULL ORDER BY project_id LOOP
        chosen := dbi_free_public_id(row_key);
        UPDATE database_instances SET public_id = chosen WHERE project_id = row_key;
        INSERT INTO database_aliases (alias_id, database_key) VALUES (row_key, row_key) ON CONFLICT (alias_id) DO NOTHING;
        INSERT INTO database_aliases (alias_id, database_key) VALUES (chosen, row_key) ON CONFLICT (alias_id) DO NOTHING;
    END LOOP;
END $$;

-- old-binary-safe: fills only the new column of the row being inserted
CREATE OR REPLACE FUNCTION dbi_fill_public_id() RETURNS TRIGGER AS $$
BEGIN
    NEW.public_id := COALESCE(NEW.public_id, dbi_free_public_id(NEW.project_id));
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: a BEFORE INSERT trigger that only sets the new column
CREATE TRIGGER dbi_fill_public_id BEFORE INSERT ON database_instances
    FOR EACH ROW EXECUTE FUNCTION dbi_fill_public_id();

-- old-binary-safe: writes only the new alias table, in the transaction of the insert
CREATE OR REPLACE FUNCTION dbi_register_aliases() RETURNS TRIGGER AS $$
BEGIN
    INSERT INTO database_aliases (alias_id, database_key) VALUES (NEW.project_id, NEW.project_id);
    IF NEW.public_id <> NEW.project_id THEN
        INSERT INTO database_aliases (alias_id, database_key) VALUES (NEW.public_id, NEW.project_id);
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: an AFTER INSERT trigger that only adds alias rows
CREATE TRIGGER dbi_register_aliases AFTER INSERT ON database_instances
    FOR EACH ROW EXECUTE FUNCTION dbi_register_aliases();

-- old-binary-safe: removes only the alias rows of the deleted database
CREATE OR REPLACE FUNCTION dbi_drop_aliases() RETURNS TRIGGER AS $$
BEGIN
    DELETE FROM database_aliases WHERE database_key = OLD.project_id;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: an AFTER DELETE trigger that only removes alias rows
CREATE TRIGGER dbi_drop_aliases AFTER DELETE ON database_instances
    FOR EACH ROW EXECUTE FUNCTION dbi_drop_aliases();
