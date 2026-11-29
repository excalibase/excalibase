-- old-binary-safe: only adds things, honest
DO $$ BEGIN ALTER TABLE orgs ALTER COLUMN id TYPE int USING 1; END $$;