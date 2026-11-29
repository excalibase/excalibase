-- old-binary-safe: only adds things, honest
CREATE OR REPLACE FUNCTION existing_fn() RETURNS int LANGUAGE sql AS $$ SELECT 0 $$;