package pgroles

import "strings"

// Migration tools replay a project's migrations in a second, empty database
// (Prisma's shadow database) and the customer's login may not create one, so
// every Postgres project has one ready beside its own (EXC-1371).

const helperDatabaseSuffix = "_shadow"

// HelperDatabaseName names the helper beside a project's database. It is
// never that database: the tools empty the helper.
func HelperDatabaseName(database string) string {
	longest := 63 - len(helperDatabaseSuffix)
	name := database[:min(len(database), longest)] + helperDatabaseSuffix
	if name == database {
		return database[:longest-1] + helperDatabaseSuffix
	}
	return name
}

// HelperDatabaseStateSQL answers ready when HelperDatabaseSQL would change
// nothing. It only reads, so it waits for nobody's lock.
func HelperDatabaseStateSQL(helper, owner string) string {
	return helperNames(helperDatabaseStateTemplate, helper, owner)
}

const helperDatabaseStateTemplate = `
SELECT 'ready' FROM pg_catalog.pg_database d
WHERE d.datname = {{HELPER}} AND pg_catalog.pg_get_userbyid(d.datdba) = {{OWNER}}
  AND d.datallowconn AND d.datconnlimit <> -2
  AND NOT EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(d.datacl, pg_catalog.acldefault('d', d.datdba))) a
    WHERE a.grantee = 0 AND a.privilege_type IN ('CONNECT', 'TEMPORARY'));`

// HelperPublicSchemaTaken is what HelperContentsSQL prints when the helper's
// public schema is not yet the owner's to drop.
const HelperPublicSchemaTaken = "public_to_hand_over"

// PinnedPathWithExtensions is what an extension install saved as a database's
// search_path when it took the value the platform's own session pins.
const PinnedPathWithExtensions = "pg_catalog,pg_temp, " + PlatformExtensionSchema

// HelperSearchPathBroken is what HelperContentsSQL prints for a helper that
// saved it: its owner cannot create a table there.
const HelperSearchPathBroken = "search_path_to_repair"

// HelperContentsSQL runs in the helper and only reads: whether public still has
// to be handed over, whether its search_path lost public, then the installed
// extensions.
func HelperContentsSQL(owner string) string {
	return helperNames(helperContentsTemplate, "", owner)
}

const helperContentsTemplate = `
SELECT '` + HelperPublicSchemaTaken + `' FROM pg_catalog.pg_namespace n
WHERE n.nspname = 'public' AND pg_catalog.pg_get_userbyid(n.nspowner) NOT IN ('pg_database_owner', {{OWNER}});
SELECT '` + HelperSearchPathBroken + `' FROM pg_catalog.pg_db_role_setting s
JOIN pg_catalog.pg_database d ON d.oid = s.setdatabase
WHERE d.datname = pg_catalog.current_database() AND s.setrole = 0
  AND 'search_path=` + PinnedPathWithExtensions + `' = ANY (s.setconfig);
SELECT extname FROM pg_catalog.pg_extension ORDER BY extname;`

func helperNames(template, helper, owner string) string {
	return strings.NewReplacer("{{HELPER}}", textLiteral(helper), ownerPlaceholder, textLiteral(owner)).Replace(template)
}

// HelperDatabaseSQL makes the helper if it is missing, owned by owner and
// closed to everybody else, opens one the owner closed to connections, and
// remakes one a crash left unusable. A database
// of that name with another owner is refused and left as it is. Each
// statement stands alone: a database cannot be created in a transaction.
func HelperDatabaseSQL(helper, owner string) string {
	return helperNames(helperDatabaseTemplate, helper, owner)
}

const helperDatabaseTemplate = `
SELECT pg_catalog.format('DROP DATABASE %I', d.datname) FROM pg_catalog.pg_database d
WHERE d.datname = {{HELPER}} AND d.datconnlimit = -2 AND pg_catalog.pg_get_userbyid(d.datdba) = {{OWNER}} \gexec
SELECT pg_catalog.format('CREATE DATABASE %I OWNER %I', {{HELPER}}, {{OWNER}})
WHERE NOT EXISTS (SELECT 1 FROM pg_catalog.pg_database d WHERE d.datname = {{HELPER}}) \gexec
DO $excalibase_helper$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_database d
    WHERE d.datname = {{HELPER}} AND pg_catalog.pg_get_userbyid(d.datdba) = {{OWNER}}) THEN
    RAISE EXCEPTION 'the helper database name is taken';
  END IF;
  IF EXISTS (SELECT 1 FROM pg_catalog.pg_database d WHERE d.datname = {{HELPER}} AND NOT d.datallowconn) THEN
    EXECUTE pg_catalog.format('ALTER DATABASE %I ALLOW_CONNECTIONS true', {{HELPER}});
  END IF;
  EXECUTE pg_catalog.format('REVOKE CONNECT, TEMPORARY ON DATABASE %I FROM PUBLIC', {{HELPER}});
END
$excalibase_helper$;
`

// HelperPublicSchemaSQL runs in the helper. A tool empties it by dropping
// public, which CloudNativePG has put pg_stat_statements into and Postgres 14
// leaves the superuser's: the database's owner has to own the schema.
const HelperPublicSchemaSQL = `DO $excalibase_helper_public$
BEGIN
  IF pg_catalog.to_regnamespace('public') IS NOT NULL THEN
    ALTER SCHEMA public OWNER TO pg_database_owner;
  END IF;
END
$excalibase_helper_public$;
`
