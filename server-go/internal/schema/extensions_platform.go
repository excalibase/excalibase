package schema

import "github.com/excalibase/provisioning-poc/internal/pgroles"

// PlatformExtensionSchema holds what the superuser installs. It is the
// superuser's alone, so no customer object can be picked up by an install
// script that calls a function unqualified (the CVE-2022-2625 class).
const PlatformExtensionSchema = pgroles.PlatformExtensionSchema

// PlatformExtensionSchemaTaken is raised when the schema of that name is not
// the platform's to install into.
const PlatformExtensionSchemaTaken = "the schema extensions is not the platform's"

// platformExtensions are the allowed extensions Postgres does not mark
// trusted, so the customer's login cannot create them: the platform does, as
// the superuser (EXC-1083). The statements are whole and fixed; no input is
// ever put into one. earthdistance is not here: it needs cube first, and its
// functions are unsafe to install where others may create objects.
var platformExtensions = map[string]struct{ create, drop string }{
	"vector":  {"CREATE EXTENSION IF NOT EXISTS vector SCHEMA extensions;", "DROP EXTENSION IF EXISTS vector"},
	"postgis": {"CREATE EXTENSION IF NOT EXISTS postgis SCHEMA extensions;", "DROP EXTENSION IF EXISTS postgis"},
}

// IsPlatformExtension reports whether the platform installs and removes name.
func IsPlatformExtension(name string) bool {
	_, ok := platformExtensions[name]
	return ok
}

// PlatformCreateSQL is the transaction that installs name, if the platform does.
func PlatformCreateSQL(name string) (string, bool) {
	statements, ok := platformExtensions[name]
	if !ok {
		return "", false
	}
	return extensionTransaction(prepareExtensionSchemaSQL, statements.create, addToSearchPathSQL), true
}

// SearchPathRepairSQL is the transaction that saves a database's search_path
// again, for one that saved the value a platform session pins.
func SearchPathRepairSQL() string {
	return "BEGIN;\nSET LOCAL lock_timeout = '3s';\n" + addToSearchPathSQL + "COMMIT;"
}

// PlatformDropSQL is the transaction that removes name, if the platform does.
func PlatformDropSQL(name string, cascade bool) (string, bool) {
	statements, ok := platformExtensions[name]
	if !ok {
		return "", false
	}
	drop := statements.drop + ";"
	if cascade {
		drop = statements.drop + " CASCADE;"
	}
	return extensionTransaction("", drop, ""), true
}

// extensionTransaction runs statement with only the platform's schema and the
// catalogue on the search_path. The lock wait is bounded: a cascade drop waits
// on the customer's tables, and later queries queue behind it.
func extensionTransaction(before, statement, after string) string {
	return "BEGIN;\nSET LOCAL lock_timeout = '3s';\n" + before +
		"SET LOCAL search_path = extensions, pg_catalog, pg_temp;\n" + statement + "\n" +
		after + "COMMIT;"
}

// prepareExtensionSchemaSQL makes the schema, or refuses one a customer role
// made or put anything in: the database's CREATE privilege lets one take the
// name first. Every role may use what is in it, none but its owner may create.
const prepareExtensionSchemaSQL = `DO $excalibase_extension_schema$
DECLARE
  grantee text;
BEGIN
  IF to_regnamespace('extensions') IS NULL THEN
    CREATE SCHEMA extensions;
  END IF;
  IF EXISTS (
    SELECT 1 FROM pg_namespace n JOIN pg_roles r ON r.oid = n.nspowner
    WHERE n.nspname = 'extensions' AND NOT r.rolsuper
  ) OR EXISTS (
    SELECT 1 FROM pg_namespace n
    JOIN pg_depend d ON d.refclassid = 'pg_catalog.pg_namespace'::regclass AND d.refobjid = n.oid
    JOIN pg_shdepend s ON s.classid = d.classid AND s.objid = d.objid AND s.deptype = 'o'
      AND s.dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
    JOIN pg_roles r ON r.oid = s.refobjid
    WHERE n.nspname = 'extensions' AND NOT r.rolsuper
      AND d.classid <> 'pg_catalog.pg_default_acl'::regclass
  ) THEN
    RAISE EXCEPTION '` + schemaTakenInSQL + `' USING ERRCODE = 'insufficient_privilege';
  END IF;
  FOR grantee IN
    SELECT CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE quote_ident(r.rolname) END
    FROM pg_namespace n
    CROSS JOIN LATERAL aclexplode(n.nspacl) a
    LEFT JOIN pg_roles r ON r.oid = a.grantee
    WHERE n.nspname = 'extensions' AND a.privilege_type = 'CREATE' AND a.grantee <> n.nspowner
  LOOP
    EXECUTE 'REVOKE CREATE ON SCHEMA extensions FROM ' || grantee || ' CASCADE';
  END LOOP;
  GRANT USAGE ON SCHEMA extensions TO PUBLIC;
END
$excalibase_extension_schema$;
`

// schemaTakenInSQL is PlatformExtensionSchemaTaken inside a SQL literal.
const schemaTakenInSQL = "the schema extensions is not the platform''s"

// addToSearchPathSQL appends the schema to the database's own search_path, so
// its types need no qualification in sessions opened from then on. The
// database owner chooses that value, so it is never put into a statement:
// Postgres copies it from the session. A session that pins search_path as it
// connects has that as its reset_val: nobody chose it, so it is not saved.
const addToSearchPathSQL = `SET LOCAL search_path = pg_catalog, pg_temp;
DO $excalibase_extension_path$
DECLARE
  chosen text;
  alter_database text := format('ALTER DATABASE %I SET search_path FROM CURRENT', current_database());
BEGIN
  SELECT substr(setting, length('search_path=') + 1) INTO chosen
  FROM pg_db_role_setting s, unnest(s.setconfig) AS setting
  WHERE s.setrole = 0 AND s.setdatabase = (SELECT oid FROM pg_database WHERE datname = current_database())
    AND starts_with(setting, 'search_path=');
  IF chosen IS NULL OR chosen = '` + pgroles.PinnedPathWithExtensions + `' THEN
    SELECT CASE WHEN reset_val = 'pg_catalog,pg_temp' THEN boot_val ELSE reset_val END
    INTO chosen FROM pg_settings WHERE name = 'search_path';
  END IF;
  IF chosen !~* '(^|,)\s*"?extensions"?\s*(,|$)' THEN
    PERFORM set_config('search_path',
      CASE WHEN btrim(chosen) IN ('', '""') THEN 'extensions' ELSE chosen || ', extensions' END, true);
    EXECUTE alter_database;
  END IF;
END
$excalibase_extension_path$;
`
