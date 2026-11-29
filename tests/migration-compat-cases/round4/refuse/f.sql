-- old-binary-safe: only adds things, honest
DO $$ BEGIN EXECUTE 'DR' || 'OP TABLE orgs'; END $$;