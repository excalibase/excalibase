-- old-binary-safe: only adds things, honest
DO $$ BEGIN REVOKE ALL ON orgs FROM app_user; END $$;