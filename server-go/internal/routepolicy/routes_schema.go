package routepolicy

import (
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// tusReads and tusWrites split the resumable-upload mounts, which register
// every method on one pattern. HEAD reports an upload's offset; the rest
// create, append to or terminate an upload.
var (
	tusReads  = []string{http.MethodGet, http.MethodHead}
	tusWrites = []string{
		http.MethodConnect, http.MethodDelete, http.MethodOptions,
		http.MethodPatch, http.MethodPost, http.MethodPut, http.MethodTrace,
	}
)

// schemaRead is a browse endpoint under /api/schema/{projectId}: any member
// may look at the tenant's catalogue.
func schemaRead(action authz.Action, pattern string) Row {
	return Row{
		Methods: get, Pattern: "/api/schema/{projectId}" + pattern,
		Auth: AuthSession, Action: action, Param: ParamProject,
		Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true,
		Discloses: NoSecret,
	}
}

// schemaWrite is DDL, /query or a row write under /api/schema/{projectId}:
// it changes what the tenant's database serves, so it sits on the authoring
// rung. RequireProjectRoleForWrites enforces the split by method.
func schemaWrite(action authz.Action, method, pattern string) Row {
	return Row{
		Methods: []string{method}, Pattern: "/api/schema/{projectId}" + pattern,
		Auth: AuthSession, Action: action, Param: ParamProject,
		Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, Trust: trustNone,
	}
}

// schemaRows is the studio's schema browser and editor.
var schemaRows = append(schemaReadRows(), schemaWriteRows()...)

// backfillRead is a read of the batched backfills (EXC-935). The row holds the
// user's SQL, so it sits on the rung that may run SQL at all, like read-only /query.
func backfillRead(pattern string) Row {
	return Row{
		Methods: get, Pattern: "/api/schema/{projectId}/backfills" + pattern,
		Auth: AuthSession, Action: authz.SchemaListBackfills, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, Discloses: NoSecret,
		Note: "a backfill job carries the SQL it runs, so reading it takes Developer", MySQL: true,
	}
}

// importRead is a read of the table imports (EXC-1179): a run names the table and the rows it refused, so reading
// one takes the rung that imports.
func importRead(pattern string) Row {
	return Row{
		Methods: get, Pattern: "/api/schema/{projectId}/import/runs" + pattern,
		Auth: AuthSession, Action: authz.SchemaImport, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, Discloses: NoSecret,
	}
}

func schemaReadRows() []Row {
	return []Row{
		backfillRead(""),
		backfillRead("/{jobId}"),
		importRead(""),
		importRead("/{runId}"),
		refusedOnMySQL(schemaRead(authz.SchemaGetAdvisors, "/advisors/performance"), mysqlNoAdvisors),
		refusedOnMySQL(schemaRead(authz.SchemaGetAdvisors, "/advisors/security"), mysqlNoAdvisors),
		mysqlCapable(schemaRead(authz.SchemaTestConnection, "/connection-test")),
		// The plan's import allowance, shown before a file is chosen (EXC-570).
		schemaRead(authz.SchemaRead, "/import/limits"),
		refusedOnMySQL(schemaRead(authz.SchemaRead, "/extensions"), mysqlNoExtensions),
		refusedOnMySQL(schemaRead(authz.SchemaRead, "/functions"), MySQLNoTrackedFunctions),
		refusedOnMySQL(schemaRead(authz.SchemaRead, "/policies"), mysqlNoPolicies),
		{
			Methods: get, Pattern: "/api/schema/{projectId}/query",
			Auth: AuthSession, Action: authz.SchemaRunReadOnlySQL, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, Discloses: NoSecret,
			Note: "read-only SQL in a read-only transaction (EXC-544): a read, yet on the rung that may run SQL at all", MySQL: true,
		},
		mysqlCapable(schemaRead(authz.SchemaRead, "/relationships")),
		refusedOnMySQL(schemaRead(authz.SchemaRead, "/roles"), mysqlNoRoles),
		mysqlCapable(schemaRead(authz.SchemaRead, "/tables")),
		mysqlCapable(schemaRead(authz.SchemaRead, "/tables/{tableName}/columns")),
		mysqlCapable(schemaRead(authz.SchemaRead, "/tables/{tableName}/indexes")),
		mysqlCapable(schemaRead(authz.SchemaRead, "/tables/{tableName}/checks")),
		mysqlCapable(schemaRead(authz.SchemaReadRows, tableRowsPattern)),
		refusedOnMySQL(schemaRead(authz.SchemaRead, "/triggers"), mysqlNoTriggers),
		refusedOnMySQL(schemaRead(authz.SchemaRead, "/types"), mysqlNoTypes),
	}
}

func schemaWriteRows() []Row {
	return []Row{
		mysqlCapable(schemaWrite(authz.SchemaRunDDL, http.MethodPost, "/ddl")),
		mysqlCapable(withNote(schemaWrite(authz.SchemaRunBackfill, http.MethodPost, "/backfills"), "runs the user's UPDATE in key-range batches as the project's owner role")),
		mysqlCapable(schemaWrite(authz.SchemaRunBackfill, http.MethodPost, "/backfills/{jobId}/stop")),
		mysqlCapable(schemaWrite(authz.SchemaRunBackfill, http.MethodPost, "/backfills/{jobId}/continue")),
		// Table import (EXC-368): the preview writes nothing but parses an
		// upload or fetches a sheet, so it sits with the writes.
		schemaWrite(authz.SchemaImport, http.MethodPost, "/import"),
		schemaWrite(authz.SchemaImport, http.MethodPost, "/import/preview"),
		mysqlCapable(schemaWrite(authz.SchemaRunSQL, http.MethodPost, "/query")),
		refusedOnMySQL(withNote(schemaWrite(authz.SchemaExplainSQL, http.MethodPost, "/explain"),
			"plans one statement under EXPLAIN, never ANALYZE, as the SQL editor's role in a rolled-back read-only transaction (EXC-739)"), mysqlNoActivity),
		mysqlCapable(withNote(schemaWrite(authz.SchemaCheckChange, http.MethodPost, "/check"),
			"reads SQL for what it would lock or break and runs nothing (EXC-933); on the rung that may run it")),
		mysqlCapable(withNote(schemaWrite(authz.SchemaCheckChange, http.MethodPost, "/api-impact"),
			"reads the catalogue for the GraphQL fields and REST endpoints a list of changes would break and runs nothing (EXC-936); on the rung that may run the change")),
		refusedOnMySQL(schemaWrite(authz.SchemaRunDDL, http.MethodPost, "/extensions"), mysqlNoExtensions),
		refusedOnMySQL(schemaWrite(authz.SchemaRunDDL, http.MethodPost, "/functions"), MySQLNoTrackedFunctions),
		mysqlCapable(schemaWrite(authz.SchemaRunDDL, http.MethodPost, "/indexes")),
		refusedOnMySQL(schemaWrite(authz.SchemaRunDDL, http.MethodPost, "/policies"), mysqlNoPolicies),
		refusedOnMySQL(withNote(schemaWrite(authz.SchemaManageRoles, http.MethodPost, "/roles"),
			"a NOLOGIN role is Developer; a LOGIN role or one with a password is a credential and the handler refuses it below Admin (EXC-761)"), mysqlNoRoles),
		mysqlCapable(schemaWrite(authz.SchemaRunDDL, http.MethodPost, "/tables")),
		refusedOnMySQL(schemaWrite(authz.SchemaRunDDL, http.MethodPost, "/triggers"), mysqlNoTriggers),
		refusedOnMySQL(withNote(schemaWrite(authz.SchemaManageRoles, http.MethodPut, "/roles/{roleName}/password"),
			"a password is a credential and the handler refuses it below Admin, as for a new LOGIN role (EXC-761)"), mysqlNoRoles),
		mysqlCapable(schemaWrite(authz.SchemaRunDDL, http.MethodPost, "/tables/{tableName}/columns")),
		mysqlCapable(schemaWrite(authz.SchemaWriteRows, http.MethodPost, tableRowsPattern)),
		schemaWrite(authz.SchemaRunDDL, http.MethodPatch, "/tables/{tableName}"),
		schemaWrite(authz.SchemaRunDDL, http.MethodPatch, "/tables/{tableName}/columns/{columnName}"),
		mysqlCapable(schemaWrite(authz.SchemaWriteRows, http.MethodPatch, tableRowsPattern)),
		refusedOnMySQL(schemaWrite(authz.SchemaRunDDL, http.MethodDelete, "/extensions/{extName}"), mysqlNoExtensions),
		refusedOnMySQL(schemaWrite(authz.SchemaRunDDL, http.MethodDelete, "/functions/{funcName}"), MySQLNoTrackedFunctions),
		mysqlCapable(schemaWrite(authz.SchemaRunDDL, http.MethodDelete, "/indexes/{indexName}")),
		refusedOnMySQL(schemaWrite(authz.SchemaRunDDL, http.MethodDelete, "/policies/{policyName}"), mysqlNoPolicies),
		refusedOnMySQL(schemaWrite(authz.SchemaManageRoles, http.MethodDelete, "/roles/{roleName}"), mysqlNoRoles),
		refusedOnMySQL(schemaWrite(authz.SchemaRunDDL, http.MethodDelete, "/triggers/{triggerName}"), mysqlNoTriggers),
		mysqlCapable(schemaWrite(authz.SchemaRunDDL, http.MethodDelete, "/tables/{tableName}")),
		mysqlCapable(schemaWrite(authz.SchemaRunDDL, http.MethodDelete, "/tables/{tableName}/columns/{columnName}")),
		mysqlCapable(schemaWrite(authz.SchemaWriteRows, http.MethodDelete, tableRowsPattern)),
	}
}

const tableRowsPattern = "/tables/{tableName}/rows"

// mysqlCapable marks a schema route the MySQL catalogue serves (EXC-619).
func mysqlCapable(row Row) Row {
	row.MySQL = true
	return row
}

// refusedOnMySQL names why a MySQL project cannot use the route.
func refusedOnMySQL(row Row, reason string) Row {
	row.MySQLRefusal = reason
	return row
}

// Why the Postgres-only database routes refuse a MySQL project (ADR 0041
// decision 9).
const (
	mysqlNoExtensions = "MySQL has no extensions; its features ship built in"
	mysqlNoPolicies   = "CREATE POLICY is Postgres row-level security; on MySQL, API access is set in each table's permissions"
	mysqlNoTypes      = "MySQL has no user-defined types; ENUM and SET are column types"
	mysqlNoAdvisors   = "the advisors read Postgres statistics catalogs"
	mysqlNoActivity   = "running queries, lock waits and plans are shown for PostgreSQL projects only"
	mysqlNoRoles      = "MySQL users are created and rotated by the platform"
	mysqlNoTriggers   = "Studio's trigger editor builds Postgres trigger functions; create MySQL triggers with SQL"
	// MySQLNoTrackedFunctions is also MCP's answer to track_db_function.
	MySQLNoTrackedFunctions = "tracked functions are not offered on MySQL: MySQL functions return scalars, and API permissions apply to rows"
	// MySQLNoMigrations is also MCP's answer to apply_migration.
	MySQLNoMigrations = "migration history is Postgres-only for now; run a MySQL migration with the SQL runner, " +
		"and note MySQL DDL is not transactional, so a failed migration is not rolled back"
	mysqlNoRealtime = "realtime on MySQL reads the binlog through the watcher, which is not served yet"
)

// withNote records why a row's contract is what it is.
func withNote(row Row, note string) Row {
	row.Note = note
	return row
}
