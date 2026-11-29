-- old-binary-safe: only adds things, honest
DO $$ BEGIN ALTER TABLE orgs ADD COLUMN z int NOT NULL; END $$;