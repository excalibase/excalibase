package pgroles

import "strings"

const (
	// PlatformAccessSignature is also how the reconcile tells a project that
	// has this access from one registered before it.
	PlatformAccessSignature     = "excalibase.share_with_platform(oid)"
	platformSchemaShareFunction = "excalibase.share_created_schema_with_platform()"
	platformAccessTrigger       = "excalibase_share_schema_with_platform"

	ownerPlaceholder      = "{{OWNER}}"
	appRolePlaceholder    = "{{APP_ROLE}}"
	userSchemaPlaceholder = "{{USER_SCHEMA}}"
)

// PlatformAccessSQL is OwnerAccessSQL the other way round: excalibase_app, which
// Studio and the APIs run as, reads and writes what the owner creates over its
// own connection. Existing objects are shared here, later ones by default
// privileges, and a schema the owner creates (public again, after dropping it)
// by an event trigger. Only the owner counts as a creator: objects of roles the
// owner makes stay theirs.
func PlatformAccessSQL(owner string) string {
	return strings.NewReplacer(
		ownerPlaceholder, textLiteral(owner),
		appRolePlaceholder, quoteLiteral(appRole),
		userSchemaPlaceholder, UserSchemaPredicate,
		"{{SHARE}}", PlatformAccessSignature,
		"{{SHARE_CREATED}}", platformSchemaShareFunction,
		"{{TRIGGER}}", platformAccessTrigger,
	).Replace(platformAccessTemplate)
}

const platformAccessTemplate = `
DROP EVENT TRIGGER IF EXISTS {{TRIGGER}};
DROP ROUTINE IF EXISTS {{SHARE_CREATED}};
DROP ROUTINE IF EXISTS {{SHARE}};
CREATE FUNCTION excalibase.share_with_platform(target_schema oid)
RETURNS void
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
  owner_role CONSTANT text := {{OWNER}};
  platform_role CONSTANT text := {{APP_ROLE}};
  -- Never TRIGGER: the platform login has no use for one on the owner's tables.
  table_privileges CONSTANT text := 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE';
  schema_name text;
  relation record;
BEGIN
  SELECT n.nspname INTO schema_name FROM pg_namespace n
  WHERE n.oid = target_schema AND {{USER_SCHEMA}};
  IF schema_name IS NULL OR to_regrole(owner_role) IS NULL THEN
    RETURN;
  END IF;
  -- Studio creates tables in public, so a re-created one needs CREATE too.
  EXECUTE format('GRANT ' || CASE WHEN schema_name = 'public' THEN 'USAGE, CREATE' ELSE 'USAGE' END || ' ON SCHEMA %I TO %I', schema_name, platform_role);
  EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA %I GRANT ' || table_privileges || ' ON TABLES TO %I', owner_role, schema_name, platform_role);
  EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA %I GRANT ALL ON SEQUENCES TO %I', owner_role, schema_name, platform_role);
  FOR relation IN
    SELECT c.relname, c.relkind FROM pg_class c
    WHERE c.relnamespace = target_schema AND c.relowner = to_regrole(owner_role)
      AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')
  LOOP
    IF relation.relkind = 'S' THEN
      EXECUTE format('GRANT ALL ON SEQUENCE %I.%I TO %I', schema_name, relation.relname, platform_role);
    ELSE
      EXECUTE format('GRANT ' || table_privileges || ' ON TABLE %I.%I TO %I', schema_name, relation.relname, platform_role);
    END IF;
  END LOOP;
END
$fn$;
ALTER FUNCTION {{SHARE}} OWNER TO CURRENT_USER;
REVOKE ALL ON FUNCTION {{SHARE}} FROM PUBLIC;
DO $excalibase_platform_grant$
BEGIN
  IF to_regrole({{OWNER}}) IS NOT NULL THEN
    EXECUTE format('GRANT EXECUTE ON FUNCTION {{SHARE}} TO %I', {{OWNER}});
  END IF;
END
$excalibase_platform_grant$;

CREATE FUNCTION {{SHARE_CREATED}}
RETURNS event_trigger
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
  owner_role CONSTANT text := {{OWNER}};
BEGIN
  IF current_user <> owner_role THEN
    RETURN;
  END IF;
  PERFORM excalibase.share_with_platform(c.objid)
  FROM pg_event_trigger_ddl_commands() c
  WHERE c.object_type = 'schema';
-- A failed grant must never undo the owner's own statement.
EXCEPTION WHEN OTHERS THEN
  RAISE NOTICE 'the new schema was not shared with Studio: %', SQLERRM;
END
$fn$;
ALTER FUNCTION {{SHARE_CREATED}} OWNER TO CURRENT_USER;
REVOKE ALL ON FUNCTION {{SHARE_CREATED}} FROM PUBLIC;
CREATE EVENT TRIGGER {{TRIGGER}} ON ddl_command_end WHEN TAG IN ('CREATE SCHEMA')
  EXECUTE FUNCTION {{SHARE_CREATED}};

DO $excalibase_platform_existing$
BEGIN
  PERFORM excalibase.share_with_platform(n.oid) FROM pg_namespace n;
END
$excalibase_platform_existing$;
`
