package provisioner

import (
	"fmt"
	"strings"
)

// The platform's MySQL users (ADR 0041 decision 5). MOCO's own moco-* users
// stay the operator's.
const (
	MySQLUserAdmin     = "admin"
	MySQLUserApp       = "excalibase_app"
	MySQLUserAuthAdmin = "auth_admin"
	MySQLUserWatcher   = "cdc_watcher"
	// MySQLUserReader is the SELECT-only login the read address names (EXC-675).
	MySQLUserReader = "excalibase_reader"
	// MySQLUserRuntime is the login apps and functions connect with (EXC-765):
	// all privileges in the project database, and nothing global.
	MySQLUserRuntime = "excalibase_runtime"
	// MySQLAuthDatabase and MySQLPlatformDatabase stand in for Postgres's
	// auth and excalibase schemas: MySQL has no schemas inside a database.
	MySQLAuthDatabase     = "auth"
	MySQLPlatformDatabase = "excalibase"
)

// MySQLAuthAdminPrivileges is what excalibase-auth's migrations and queries
// use in the auth database, and nothing more (EXC-626).
const MySQLAuthAdminPrivileges = "SELECT, INSERT, UPDATE, DELETE, CREATE, ALTER, INDEX, DROP, REFERENCES"

// MySQLAppAuthRevokeSQL takes from excalibase_app the read grant on the auth
// database it held before EXC-628: only auth_admin reaches the end users'
// tables, and a cluster restored from an older backup still carries it.
const MySQLAppAuthRevokeSQL = "REVOKE IF EXISTS ALL PRIVILEGES ON `" + MySQLAuthDatabase + "`.* FROM '" + MySQLUserApp + "'@'%' IGNORE UNKNOWN USER;"

// MySQLEndUserSignInsEndSQL ends what a restored database holds of its end
// users' sign-ins, one-time links and codes, sign-ins in flight included
// (EXC-662), keeping the users (EXC-635) and the API keys (EXC-1292).
// Tables the auth service has not created yet are skipped.
var MySQLEndUserSignInsEndSQL = mysqlIfAuthTable("refresh_tokens", "DELETE FROM `auth`.`refresh_tokens`") +
	mysqlIfAuthTable("password_reset_tokens", "DELETE FROM `auth`.`password_reset_tokens`") +
	mysqlIfAuthTable("email_verification_tokens", "DELETE FROM `auth`.`email_verification_tokens`") +
	mysqlIfAuthTable("email_change_tokens", "DELETE FROM `auth`.`email_change_tokens`") +
	mysqlIfAuthTable("email_otps", "DELETE FROM `auth`.`email_otps`") +
	mysqlIfAuthTable("auth_codes", "DELETE FROM `auth`.`auth_codes`") +
	mysqlIfAuthTable("flow_states", "DELETE FROM `auth`.`flow_states`") +
	mysqlIfAuthTable("mfa_challenges", "DELETE FROM `auth`.`mfa_challenges`")

// MySQLEndUserSessionsRevokeSQL ends, in a copy restored into a new project,
// the sign-ins and the source's API keys.
var MySQLEndUserSessionsRevokeSQL = MySQLEndUserSignInsEndSQL +
	mysqlIfAuthTable("api_keys", "UPDATE `auth`.`api_keys` SET revoked_at = UTC_TIMESTAMP(6) WHERE revoked_at IS NULL")

// mysqlIfAuthTable runs statement when the auth database holds table.
func mysqlIfAuthTable(table, statement string) string {
	return fmt.Sprintf("SET @statement = IF(EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema = %s AND table_name = %s), %s, 'DO 0');\n"+
		"PREPARE statement FROM @statement;\nEXECUTE statement;\nDEALLOCATE PREPARE statement;\n",
		mysqlString(MySQLAuthDatabase), mysqlString(table), mysqlString(statement))
}

// MySQLQueryStatsGrantSQL lets the platform login read and clear the statement
// digests for the slow-queries page (EXC-654): only the normalized columns, never
// QUERY_SAMPLE_TEXT, which keeps literals; DROP is what TRUNCATE needs.
const MySQLQueryStatsGrantSQL = "GRANT SELECT (`SCHEMA_NAME`, `DIGEST_TEXT`, `COUNT_STAR`, `SUM_TIMER_WAIT`, `SUM_ROWS_SENT`, `SUM_ROWS_AFFECTED`), DROP ON `performance_schema`.`events_statements_summary_by_digest` TO '" + MySQLUserApp + "'@'%';"

// MySQLPasswords are the passwords the platform users are created with. An
// empty Reader or Runtime leaves any such login the database holds locked.
type MySQLPasswords struct {
	Admin, App, AuthAdmin, Watcher, Reader, Runtime string
}

// MySQLPlatformUsersSQL creates the auth and platform databases and the
// platform users with their grants. Users that exist (a restored cluster) get
// the given passwords, so vault stays the record of what opens the database.
func MySQLPlatformUsersSQL(projectDatabase string, passwords MySQLPasswords) string {
	// Grants name a database as a pattern, where _ and % match other names:
	// a project database "aut_" would reach "auth". They are escaped there only.
	project, auth, platform := mysqlGrantIdent(projectDatabase), mysqlGrantIdent(MySQLAuthDatabase), mysqlGrantIdent(MySQLPlatformDatabase)
	var sql strings.Builder
	fmt.Fprintf(&sql, "CREATE DATABASE IF NOT EXISTS %s;\nCREATE DATABASE IF NOT EXISTS %s;\n", mysqlIdent(MySQLAuthDatabase), mysqlIdent(MySQLPlatformDatabase))
	for _, user := range []struct{ name, password string }{
		{MySQLUserAdmin, passwords.Admin}, {MySQLUserApp, passwords.App},
		{MySQLUserAuthAdmin, passwords.AuthAdmin}, {MySQLUserWatcher, passwords.Watcher},
	} {
		fmt.Fprintf(&sql, "CREATE USER IF NOT EXISTS %s IDENTIFIED BY %s REQUIRE SSL;\n%s\n",
			mysqlAccount(user.name), mysqlString(user.password), MySQLAlterUserSQL(user.name, user.password))
	}
	sql.WriteString(mysqlWildcardRevokeSQL(projectDatabase))
	const all = "ALL PRIVILEGES"
	for _, grant := range []string{
		grantOn(all, project, MySQLUserAdmin),
		grantOn(all, project, MySQLUserApp),
		grantOn(all, platform, MySQLUserApp),
		grantOn(MySQLAuthAdminPrivileges, auth, MySQLUserAuthAdmin),
		"REPLICATION SLAVE, REPLICATION CLIENT ON *.* TO " + mysqlAccount(MySQLUserWatcher),
		grantOn("SELECT", project, MySQLUserWatcher),
	} {
		fmt.Fprintf(&sql, "GRANT %s;\n", grant)
	}
	sql.WriteString(MySQLAppAuthRevokeSQL + "\n")
	sql.WriteString(mysqlReaderSQL(project, passwords.Reader))
	sql.WriteString(mysqlRuntimeSQL(project, passwords.Runtime))
	return sql.String()
}

// mysqlRuntimeSQL creates the apps' login with every privilege in the project
// database and none outside it: no CREATE USER, no GRANT OPTION, no SUPER, so
// code holding it cannot create or change another login. Without a password,
// one a restored copy brought is locked.
func mysqlRuntimeSQL(quotedProject, password string) string {
	runtime := mysqlAccount(MySQLUserRuntime)
	if password == "" {
		return "ALTER USER IF EXISTS " + runtime + " ACCOUNT LOCK;\n"
	}
	return fmt.Sprintf("CREATE USER IF NOT EXISTS %s IDENTIFIED BY %s REQUIRE SSL;\n%s\nALTER USER %s ACCOUNT UNLOCK;\nGRANT %s;\n",
		runtime, mysqlString(password), MySQLAlterUserSQL(MySQLUserRuntime, password), runtime,
		grantOn("ALL PRIVILEGES", quotedProject, MySQLUserRuntime))
}

// mysqlGrantIdent quotes a database name for a GRANT, where _ and % are
// wildcards unless escaped.
func mysqlGrantIdent(name string) string {
	escaped := strings.NewReplacer("_", `\_`, "%", `\%`).Replace(name)
	return mysqlIdent(escaped)
}

// mysqlWildcardRevokeSQL takes back the grants an earlier run made with the
// database's name as a pattern. Revoking by the same text removes exactly
// those entries, and the escaped grants that follow replace them.
func mysqlWildcardRevokeSQL(projectDatabase string) string {
	if !strings.ContainsAny(projectDatabase, "_%") {
		return ""
	}
	var sql strings.Builder
	for _, user := range []string{MySQLUserAdmin, MySQLUserApp, MySQLUserWatcher, MySQLUserReader, MySQLUserRuntime} {
		fmt.Fprintf(&sql, "REVOKE IF EXISTS ALL PRIVILEGES ON %s.* FROM %s IGNORE UNKNOWN USER;\n", mysqlIdent(projectDatabase), mysqlAccount(user))
	}
	return sql.String()
}

// mysqlReaderSQL creates the reader with SELECT on the project database and
// nothing else. Without a password, a reader a restored copy brought is locked.
func mysqlReaderSQL(quotedProject, password string) string {
	reader := mysqlAccount(MySQLUserReader)
	if password == "" {
		return "ALTER USER IF EXISTS " + reader + " ACCOUNT LOCK;\n"
	}
	return fmt.Sprintf("CREATE USER IF NOT EXISTS %s IDENTIFIED BY %s REQUIRE SSL;\n%s\nALTER USER %s ACCOUNT UNLOCK;\nGRANT %s;\n",
		reader, mysqlString(password), MySQLAlterUserSQL(MySQLUserReader, password), reader,
		grantOn("SELECT, SHOW VIEW", quotedProject, MySQLUserReader))
}

// grantOn is "privileges ON `database`.* TO 'user'@'%'".
func grantOn(privileges, quotedDatabase, user string) string {
	return privileges + " ON " + quotedDatabase + ".* TO " + mysqlAccount(user)
}

// MySQLAlterUserSQL sets a platform user's password, TLS still required.
func MySQLAlterUserSQL(user, password string) string {
	return fmt.Sprintf("ALTER USER %s IDENTIFIED BY %s REQUIRE SSL;", mysqlAccount(user), mysqlString(password))
}

func mysqlAccount(user string) string { return mysqlString(user) + "@'%'" }

// mysqlString quotes a string literal for MySQL's default sql_mode, where a
// backslash escapes.
func mysqlString(value string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(value)
	return "'" + escaped + "'"
}

func mysqlIdent(name string) string { return "`" + strings.ReplaceAll(name, "`", "``") + "`" }

// MySQLAccount and MySQLGrantIdent quote a platform login and a database name for a GRANT or REVOKE.
func MySQLAccount(name string) string    { return mysqlAccount(name) }
func MySQLGrantIdent(name string) string { return mysqlGrantIdent(name) }
