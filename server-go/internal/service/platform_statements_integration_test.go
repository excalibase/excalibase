//go:build integration

package service

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/platformsql"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1082: the platform's catalog reads run as excalibase_app, the role the
// customer's Studio SQL and the API run as. Only the marker tells them apart.

const (
	// The two differ in shape, not only in alias: pg_stat_statements' query id
	// ignores aliases, and two statements of one shape are one entry.
	platformCatalogRead = "SELECT " + platformsql.Marker + " count(*) AS platform_catalog_marker FROM orders WHERE id < 0"
	customerCatalogRead = "SELECT count(*) AS customer_visible_marker FROM orders WHERE secret_note IS NULL"
)

// markerPostgresVersions: 18 is the major the project databases run, and the one
// that cuts a comment in FRONT of a statement out of pg_stat_statements' text.
var markerPostgresVersions = map[string]func(*testing.T) *rolePostgres{
	"postgres 16":            startStatsPostgres,
	"postgres 17":            func(t *testing.T) *rolePostgres { return startStatsPostgresImage(t, testimages.Postgres17Alpine) },
	"postgres 18":            func(t *testing.T) *rolePostgres { return startStatsPostgresImage(t, testimages.Postgres18) },
	"oldest catalogued CNPG": startStatsCNPGPostgres,
}

// storedTexts is every statement text pg_stat_statements holds for role, read
// as the superuser, with no filter at all.
func storedTexts(t *testing.T, pg *rolePostgres, role string) string {
	t.Helper()
	db := pg.connectTo(t, "postgres", "p", "app")
	rows, err := db.Query("SELECT s.query FROM pg_stat_statements s JOIN pg_roles r ON r.oid = s.userid WHERE r.rolname = $1", role)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var all []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatal(err)
		}
		all = append(all, text)
	}
	return strings.Join(all, "\n")
}

func TestIntegration_SlowQueriesLeaveOutThePlatformsOwnStatements(t *testing.T) {
	t.Parallel()
	for name, start := range markerPostgresVersions {
		t.Run(name, func(t *testing.T) { slowQueriesLeaveOutThePlatform(t, start(t)) })
	}
}

func slowQueriesLeaveOutThePlatform(t *testing.T, pg *rolePostgres) {
	t.Helper()
	statsWorkload(t, pg)
	app := pg.connectTo(t, "excalibase_app", "app-pw", "app")
	introspector := schema.NewIntrospector()
	if _, err := introspector.GetTables(context.Background(), app, "public"); err != nil {
		t.Fatal(err)
	}
	if _, err := introspector.GetColumns(context.Background(), app, "public", "orders"); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{platformCatalogRead, customerCatalogRead} {
		if _, err := app.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}

	// Control: the unfiltered store holds all of them for the same role, and the
	// marker is still the first thing in the stored text.
	stored := storedTexts(t, pg, "excalibase_app")
	for _, want := range []string{"SELECT " + platformsql.Marker + " count(*) AS platform_catalog_marker", "customer_visible_marker", "information_schema.tables"} {
		if !strings.Contains(stored, want) {
			t.Fatalf("pg_stat_statements lost %q (the control proves nothing):\n%s", want, stored)
		}
	}

	report, err := statsService(pg).List(context.Background(), "p1", "total", 100)
	if err != nil {
		t.Fatal(err)
	}
	var shown []string
	for _, q := range report.Queries {
		shown = append(shown, q.Query)
	}
	text := strings.Join(shown, "\n")
	if !strings.Contains(text, "customer_visible_marker") {
		t.Errorf("the customer's own statement is not listed:\n%s", text)
	}
	for _, refused := range []string{"platform_catalog_marker", "information_schema.tables", "information_schema.columns", platformsql.Marker} {
		if strings.Contains(text, refused) {
			t.Errorf("the platform's own statement %q is listed:\n%s", refused, text)
		}
	}
}

// openPinned holds one connection, so its backend pid is known.
func openPinned(t *testing.T, db *sql.DB) (*sql.Conn, int) {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var pid int
	if err := conn.QueryRowContext(context.Background(), "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return conn, pid
}

func sleepIn(conn *sql.Conn, ctx context.Context, statement string, done chan<- struct{}) {
	_, _ = conn.ExecContext(ctx, statement)
	done <- struct{}{}
}

func TestIntegration_RunningQueriesLeaveOutThePlatformsOwnSessions(t *testing.T) {
	t.Parallel()
	for name, start := range markerPostgresVersions {
		t.Run(name, func(t *testing.T) { runningQueriesLeaveOutThePlatform(t, start(t)) })
	}
}

func runningQueriesLeaveOutThePlatform(t *testing.T, pg *rolePostgres) {
	t.Helper()
	statsWorkload(t, pg)
	svc := activityIntegrationService(pg)
	app := pg.connectTo(t, "excalibase_app", "app-pw", "app")
	platformConn, platformPID := openPinned(t, app)
	customerConn, customerPID := openPinned(t, app)
	idleConn, idlePID := openPinned(t, app)

	// An idle platform session: its last statement is a platform read.
	if _, err := idleConn.ExecContext(context.Background(), platformCatalogRead); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	done := make(chan struct{}, 2)
	// A long query from the platform (leading comment, indented) and a long one from the customer.
	go sleepIn(platformConn, ctx, "\n\tSELECT "+platformsql.Marker+"\npg_sleep(40) AS platform_long", done)
	go sleepIn(customerConn, ctx, "SELECT pg_sleep(40) AS customer_long", done)

	report, _ := waitForSession(t, svc, func(s ActivitySession) bool { return s.PID == customerPID })
	pids := map[int]bool{}
	for _, s := range report.Sessions {
		pids[s.PID] = true
	}
	if pids[platformPID] || pids[idlePID] {
		t.Errorf("the platform's sessions are listed: platform %d idle %d in %+v", platformPID, idlePID, report.Sessions)
	}

	// Control: both long queries are running, as the same role, and the idle
	// session's last statement is the marked one: only the filter hides them.
	direct := pg.connectTo(t, "postgres", "p", "app")
	var running int
	if err := direct.QueryRow("SELECT count(*) FROM pg_stat_activity WHERE pid = ANY($1) AND state = 'active' AND usename = 'excalibase_app'",
		"{"+itoa(platformPID)+","+itoa(customerPID)+"}").Scan(&running); err != nil || running != 2 {
		t.Fatalf("control: %d active sessions of the app role, err %v", running, err)
	}
	var idleText string
	if err := direct.QueryRow("SELECT query FROM pg_stat_activity WHERE pid = $1", idlePID).Scan(&idleText); err != nil || !platformsql.IsMarked(idleText) {
		t.Fatalf("control: the idle session's last statement is %q, err %v", idleText, err)
	}
	if report.Total != len(report.Sessions) {
		t.Errorf("total %d counts sessions that are not listed (%d)", report.Total, len(report.Sessions))
	}
	cancel()
	<-done
	<-done
}

func itoa(n int) string { return strconv.Itoa(n) }

// pgExecer lets PerformanceService, which reaches a single host's database
// through its container, reach the test container the same way.
type pgExecer struct{ pg *rolePostgres }

func (e pgExecer) ExecInContainerStdin(ctx context.Context, _ string, cmd []string, stdin string) (string, error) {
	return e.pg.execer()(ctx, cmd, stdin)
}

// The Performance page's probes, the restore probe and the catalog reads all
// run, then the Slow queries list is read: not one of them is in it (EXC-1082).
func TestIntegration_SlowQueriesAfterThePerformancePageListNothingOfThePlatform(t *testing.T) {
	t.Parallel()
	for name, start := range markerPostgresVersions {
		t.Run(name, func(t *testing.T) { performancePageThenSlowQueries(t, start(t)) })
	}
}

func performancePageThenSlowQueries(t *testing.T, pg *rolePostgres) {
	t.Helper()
	statsWorkload(t, pg)
	ctx := context.Background()
	// The page's probes connect to the maintenance database, as psql does with no -d.
	pg.psqlIn(t, "postgres", "CREATE EXTENSION IF NOT EXISTS pg_stat_statements")
	inst := statsProjects(&domain.DatabaseInstance{ProjectID: "p2", Namespace: "perf-p2", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeDocker, Status: "ACTIVE", DatabaseName: "app"})
	perf := NewPerformanceService(inst, nil).WithDocker(pgExecer{pg: pg})
	if summary, err := perf.GetSummary(ctx, "p2"); err != nil || !summary.Available {
		t.Fatalf("performance summary: %+v, %v", summary, err)
	}
	if _, err := perf.GetTopQueries(ctx, "p2", 50); err != nil {
		t.Fatal(err)
	}
	if _, err := perf.GetWaitEvents(ctx, "p2"); err != nil {
		t.Fatal(err)
	}

	// The platform's reads as the project's login: the restore probe and the
	// catalog reads Studio's pages make.
	app := pg.connectTo(t, "excalibase_app", "app-pw", "app")
	var one int
	if err := app.QueryRowContext(ctx, probeSQL).Scan(&one); err != nil {
		t.Fatal(err)
	}
	introspector := schema.NewIntrospector()
	if _, err := introspector.GetTables(ctx, app, "public"); err != nil {
		t.Fatal(err)
	}
	if _, err := introspector.GetExtensions(ctx, app); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Exec(customerCatalogRead); err != nil {
		t.Fatal(err)
	}

	report, err := statsService(pg).List(ctx, "p1", "total", 100)
	if err != nil {
		t.Fatal(err)
	}
	var shown []string
	for _, q := range report.Queries {
		shown = append(shown, q.Query)
	}
	text := strings.Join(shown, "\n")
	if !strings.Contains(text, "customer_visible_marker") {
		t.Errorf("the customer's own statement is not listed:\n%s", text)
	}
	for _, refused := range []string{"pg_stat_database", "pg_extension", "pg_size_pretty", "pg_stat_activity", "pg_available_extensions",
		"information_schema", "pg_catalog", "SELECT $1\n", platformsql.Marker} {
		if strings.Contains(text+"\n", refused) {
			t.Errorf("the platform's statement %q is listed:\n%s", refused, text)
		}
	}
}
