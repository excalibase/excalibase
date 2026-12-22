package pgroles

// What puts a dropped public schema back into use (EXC-1077), a statement at a
// time: the state is read as the platform login, the schema is made as the
// owner, and the platform login then shares it again.

// PublicSchemaStateSQL answers two flags: public is gone, and the platform
// login's default privileges in it are, which a dropped schema takes with it.
const PublicSchemaStateSQL = `SELECT /* excalibase:platform */ to_regnamespace('public') IS NULL,
  NOT EXISTS (SELECT 1 FROM pg_default_acl a
    WHERE a.defaclrole = to_regrole(current_user) AND a.defaclnamespace = to_regnamespace('public') AND a.defaclobjtype = 'r')`

// CreatePublicSchemaSQL makes public as Postgres does. PlatformAccessSQL's
// trigger gives the platform login its rights on it.
const CreatePublicSchemaSQL = `CREATE /* excalibase:platform */ SCHEMA IF NOT EXISTS public AUTHORIZATION pg_database_owner;
GRANT USAGE ON SCHEMA public TO PUBLIC`

// SharePublicSchemaSQL runs as excalibase_app: what it creates in public is the
// owner's to use, and the read-only login's to read, as before the drop.
const SharePublicSchemaSQL = `DO /* excalibase:platform */ $excalibase_public_share$
BEGIN
  PERFORM excalibase.share_with_owner(to_regnamespace('public'));
  IF to_regrole('` + ReaderRole + `') IS NOT NULL THEN
    ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO ` + ReaderRole + `;
    ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON SEQUENCES TO ` + ReaderRole + `;
  END IF;
END
$excalibase_public_share$;
`
