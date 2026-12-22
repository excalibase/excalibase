package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/platformsql"
)

// pg_stat_statements is read as the superuser: a lesser role sees other
// roles' statements as "<insufficient privilege>". The superuser's own rows
// are filtered out with every platform role's, so nothing the platform ran
// (role passwords included) is ever answered.

// projectStatementRoleFilter keeps the statements of the project's roles: the
// owner's, every role the owner created, and excalibase_app, as which the API
// engine and Studio's SQL run. It refuses superusers, replication logins,
// Postgres' own roles and every other platform login.
var projectStatementRoleFilter = buildProjectStatementRoleFilter()

func buildProjectStatementRoleFilter() string {
	names := make([]string, 0, len(pgroles.ReservedNames()))
	for _, name := range pgroles.ReservedNames() {
		if name != roleApp && name != roleRuntime {
			names = append(names, sqlQuote(name))
		}
	}
	prefixes := make([]string, 0, len(pgroles.ReservedPrefixes()))
	for _, prefix := range pgroles.ReservedPrefixes() {
		prefixes = append(prefixes, sqlQuote(prefix))
	}
	return "NOT r.rolsuper AND NOT r.rolreplication AND (r.rolname IN (" + sqlQuote(roleApp) + ", " + sqlQuote(roleRuntime) + ") OR NOT (" +
		"lower(r.rolname) = ANY (ARRAY[" + strings.Join(names, ", ") + "]::text[])" +
		" OR EXISTS (SELECT 1 FROM unnest(ARRAY[" + strings.Join(prefixes, ", ") + "]::text[]) AS p(prefix)" +
		" WHERE starts_with(lower(r.rolname), p.prefix))))"
}

// notPlatformStatement is true for a row whose statement text does not carry the
// marker the platform puts in its own statements (EXC-1082). The platform's
// catalog reads run as excalibase_app, the same role as the customer's Studio SQL
// and the API, so the role cannot tell them apart; the marker comment can. The
// marker sits just after the statement's first keyword, because Postgres 18
// cuts a comment in front of a statement out of pg_stat_statements' text; the
// same window is used by platformsql.IsMarked. pg_stat_activity keeps leading
// white space, so it is skipped.
func notPlatformStatement(column string) string {
	return "NOT coalesce(strpos(left(ltrim(" + column + ", E' \\t\\r\\n'), " + strconv.Itoa(platformsql.SearchWindow) + "), " +
		sqlQuote(platformsql.Marker) + ") > 0, false)"
}

func sqlQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

// statsSchemaLookup finds the extension's schema, and only while the library
// is preloaded: before that its views raise instead of answering.
const statsSchemaLookup = `SELECT n.nspname INTO stats_schema
  FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
  WHERE e.extname = 'pg_stat_statements'
    AND 'pg_stat_statements' = ANY (string_to_array(replace(current_setting('shared_preload_libraries'), ' ', ''), ','));
  IF stats_schema IS NULL THEN
    RETURN NULL;
  END IF;`

const projectDatabaseOID = `(SELECT d.oid FROM pg_database d WHERE d.datname = current_database())`

// statsTarget is where the statistics are read: the project database itself
// on Kubernetes, where CloudNativePG creates the extension in it; on a single
// host the maintenance database, filtered to the project database by name, so
// the superuser never connects to a database the owner owns (EXC-673).
type statsTarget struct {
	connectTo   string
	databaseOID string
}

func statsTargetOf(inst *domain.DatabaseInstance) statsTarget {
	if inst.DeploymentMode == domain.ModeDocker {
		return statsTarget{connectTo: "postgres",
			databaseOID: `(SELECT d.oid FROM pg_catalog.pg_database d WHERE d.datname = ` + sqlQuote(inst.DatabaseName) + `)`}
	}
	return statsTarget{connectTo: inst.DatabaseName, databaseOID: projectDatabaseOID}
}

// The functions live in the session's pg_temp and go with it.
func queryStatsFunctionSQL(databaseOID string) string {
	return `SET statement_timeout = '10s';
CREATE FUNCTION pg_temp.excalibase_query_stats(sort_by text, max_rows integer) RETURNS text
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $excalibase_stats$
DECLARE
  stats_schema text;
  result text;
BEGIN
  ` + statsSchemaLookup + `
  EXECUTE format($q$WITH grouped AS (
      SELECT s.query, sum(s.calls) AS calls, sum(s.total_exec_time) AS total_ms,
        coalesce(sum(s.total_exec_time) / nullif(sum(s.calls), 0), 0) AS mean_ms, sum(s.rows) AS rows
      FROM %I.pg_stat_statements s JOIN pg_roles r ON r.oid = s.userid
      WHERE s.dbid = ` + databaseOID + ` AND ` + projectStatementRoleFilter + `
        AND ` + notPlatformStatement("s.query") + `
      GROUP BY s.query
    ), top AS (
      SELECT grouped.*, CASE WHEN $1 = 'mean' THEN grouped.mean_ms ELSE grouped.total_ms END AS sort_key
      FROM grouped ORDER BY sort_key DESC LIMIT $2
    )
    SELECT json_build_object(
      'queries', (SELECT coalesce(json_agg(json_build_object('query', top.query, 'calls', top.calls,
        'totalTimeMs', top.total_ms, 'meanTimeMs', top.mean_ms, 'rows', top.rows) ORDER BY top.sort_key DESC), '[]') FROM top),
      'slowCount', (SELECT count(*) FROM grouped WHERE grouped.mean_ms > $3),
      'avgMeanMs', (SELECT avg(grouped.mean_ms) FROM grouped))::text$q$, stats_schema)
    INTO result USING sort_by, max_rows, ` + strconv.Itoa(slowStatementMs) + `;
  RETURN result;
END
$excalibase_stats$;
`
}

func resetQueryStatsSQL(databaseOID string) string {
	return `SET statement_timeout = '10s';
CREATE FUNCTION pg_temp.excalibase_reset_query_stats() RETURNS text
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $excalibase_stats$
DECLARE
  stats_schema text;
  project_role oid;
  project_database oid;
BEGIN
  ` + statsSchemaLookup + `
  project_database := ` + databaseOID + `;
  IF project_database IS NULL THEN
    RETURN NULL;
  END IF;
  FOR project_role IN SELECT r.oid FROM pg_roles r WHERE ` + projectStatementRoleFilter + ` LOOP
    EXECUTE format('SELECT %I.pg_stat_statements_reset($1, $2, 0)', stats_schema) USING project_role, project_database;
  END LOOP;
  RETURN 'reset';
END
$excalibase_stats$;
SELECT pg_temp.excalibase_reset_query_stats();
`
}

// slowStatementMs is the mean time at which a statement counts as slow.
const slowStatementMs = 1000

// statementReport is the statistics function's answer: the costliest
// statements, and the slow count and average over all of them.
type statementReport struct {
	Queries   []SlowQuery `json:"queries"`
	SlowCount int         `json:"slowCount"`
	AvgMeanMs *float64    `json:"avgMeanMs"`
}

// queryStatsScript reads the project's statements; sort and limit are checked values.
func queryStatsScript(target statsTarget, sort string, limit int) string {
	return queryStatsFunctionSQL(target.databaseOID) + "SELECT pg_temp.excalibase_query_stats(" + sqlQuote(sort) + ", " + strconv.Itoa(limit) + ");\n"
}

// queryStatsPsql runs script as the superuser in the project database, the
// session pinned against the owner's database settings and guarded as every
// platform superuser script is.
func queryStatsPsql(dbName string, serverVersionNum int, script string) []string {
	return []string{"psql", "-X", "-q", "-t", "-A", "-v", "ON_ERROR_STOP=1", "-U", "postgres",
		"-d", superuserConninfo(dbName, serverVersionNum), "-c", sessionGuardSQL + script}
}

// runStatsScript runs script on the primary exec reaches and returns its answer.
func runStatsScript(ctx context.Context, exec roleSQLExecer, inst *domain.DatabaseInstance, script string) (string, error) {
	database := statsTargetOf(inst).connectTo
	version := probeServerVersionNum(ctx, exec, database)
	out, err := exec(ctx, queryStatsPsql(database, version, script), "")
	if err != nil {
		return "", fmt.Errorf("read query statistics of %s: %w", inst.ProjectID, err)
	}
	return psqlAnswer(out), nil
}

// readPostgresStatements is nil while statistics are not on.
func readPostgresStatements(ctx context.Context, exec roleSQLExecer, inst *domain.DatabaseInstance, sort string, limit int) (*statementReport, error) {
	answer, err := runStatsScript(ctx, exec, inst, queryStatsScript(statsTargetOf(inst), sort, limit))
	if err != nil || answer == "" {
		return nil, err
	}
	report := &statementReport{}
	if err := json.Unmarshal([]byte(answer), report); err != nil || report.Queries == nil {
		return nil, fmt.Errorf("read query statistics of %s: unexpected answer", inst.ProjectID)
	}
	return report, nil
}

func (s *QueryStatsService) runPostgres(ctx context.Context, inst *domain.DatabaseInstance, script string) (string, error) {
	psql, err := s.databases.primaryPsql(ctx, inst)
	if err != nil {
		return "", err
	}
	return runStatsScript(ctx, psql, inst, script)
}

func (s *QueryStatsService) listPostgres(ctx context.Context, inst *domain.DatabaseInstance, sort string, limit int) (*SlowQueryReport, error) {
	psql, err := s.databases.primaryPsql(ctx, inst)
	if err != nil {
		return nil, err
	}
	statements, err := readPostgresStatements(ctx, psql, inst, sort, limit)
	if err != nil {
		return nil, err
	}
	report := emptyReport(engineNamePostgres, sort)
	if statements == nil {
		return report, nil
	}
	report.Queries = statements.Queries
	report.Enabled = true
	return report, nil
}

func (s *QueryStatsService) resetPostgres(ctx context.Context, inst *domain.DatabaseInstance) error {
	answer, err := s.runPostgres(ctx, inst, resetQueryStatsSQL(statsTargetOf(inst).databaseOID))
	if err != nil {
		return err
	}
	if answer != "reset" {
		return ErrQueryStatsOff
	}
	return nil
}

// psqlAnswer is psql's answer: notices on stderr come before it.
func psqlAnswer(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
