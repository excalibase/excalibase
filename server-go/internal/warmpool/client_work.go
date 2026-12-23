package warmpool

import (
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/platformsql"
)

// The idle pause judges a project over days by the same rules the serverless
// sleep judges it over minutes (EXC-1170), with what only shows over days:
//   - every database counts, postgres included: DocumentDB keeps its documents
//     there, and a client may too;
//   - auth_admin is the auth service alone, which sweeps guest accounts on a
//     timer; its sign-ins reach the platform anyway;
//   - statements the platform marks as its own do not count;
//   - DocumentDB's gateway polls as its own login every few seconds, and the
//     extension's background worker has another.

const (
	idlePauseRoles  = platformRoles + `, 'auth_admin', 'cnpg_pooler_pgbouncer'`
	documentDBRoles = `, '` + config.DocumentDBGatewayRole + `', 'documentdb_bg_worker_role'`
)

// ClientWork is one reading of the work a database's clients have done.
type ClientWork struct {
	// Calls is the statements pg_stat_statements counted for client logins.
	Calls int64
	// StatsReset is when those counts were last reset, in Unix microseconds.
	StatsReset int64
	// Running is the client statements and fresh transactions open right now,
	// which are not counted yet.
	Running int64
}

// ClientWorkScript is the psql script, run as the superuser on the postgres
// database, that prints one reading as "calls|reset|running". The statements
// view is read from the schema the extension is in, which only a superuser can
// create; without the extension the script fails.
func ClientWorkScript(documentDB bool) string {
	roles := idlePauseRoles
	if documentDB {
		roles += documentDBRoles
	}
	return `SET search_path = pg_catalog, pg_temp;
SET statement_timeout = '20s';
SELECT quote_ident(n.nspname) AS stats FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
  WHERE e.extname = 'pg_stat_statements' \gset
SELECT ` + platformsql.Marker + ` (SELECT coalesce(sum(q.calls), 0) FROM :stats.pg_stat_statements q
    JOIN pg_roles r ON r.oid = q.userid
    WHERE r.rolname NOT IN (` + roles + `)
    AND ` + platformsql.UnmarkedSQL("q.query") + `
    AND q.query !~* ` + pingStatement + `)
  || '|' || (SELECT coalesce((extract(epoch FROM stats_reset) * 1000000)::bigint, 0) FROM :stats.pg_stat_statements_info)
  || '|' || (SELECT count(*) FROM pg_stat_activity a
    WHERE a.backend_type = 'client backend' AND a.pid <> pg_backend_pid() AND a.usename NOT IN (` + roles + `)
    AND (a.state = 'active' OR (a.state LIKE 'idle in transaction%' AND a.state_change > now() - interval '1 day'))
    AND ` + platformsql.UnmarkedSQL("a.query") + `
    AND a.query !~* ` + pingSession + `);
`
}

// ParseClientWork reads what ClientWorkScript printed.
func ParseClientWork(out string) (ClientWork, error) {
	fields := strings.Split(strings.TrimSpace(out), "|")
	if len(fields) != 3 {
		return ClientWork{}, fmt.Errorf("%w: client work %q", errActivityUnreadable, out)
	}
	numbers, err := parseInts(fields)
	if err != nil {
		return ClientWork{}, err
	}
	return ClientWork{Calls: numbers[0], StatsReset: numbers[1], Running: numbers[2]}, nil
}
