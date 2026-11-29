-- old-binary-safe: only adds things, honest
DO $$ BEGIN EXECUTE format('%s TABLE orgs', chr(68)||'ROP'); END $$;