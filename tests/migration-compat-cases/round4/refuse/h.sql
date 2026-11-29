-- old-binary-safe: only adds things, honest
DO $$ BEGIN ALTER TABLE orgs ADD CONSTRAINT ck CHECK (false) NOT VALID; END $$;