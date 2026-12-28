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

// HelperDatabaseSQL makes the helper if it is missing, owned by owner and
// closed to everybody else, and remakes one a crash left unusable. A database
// of that name with another owner is refused and left as it is. Each
// statement stands alone: a database cannot be created in a transaction.
func HelperDatabaseSQL(helper, owner string) string {
	return strings.NewReplacer("{{HELPER}}", textLiteral(helper), ownerPlaceholder, textLiteral(owner)).
		Replace(helperDatabaseTemplate)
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
