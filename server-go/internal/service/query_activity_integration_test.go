//go:build integration

package service

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

func activityIntegrationService(pg *rolePostgres) *ActivityService {
	inst := &domain.DatabaseInstance{ProjectID: "p1", Namespace: "org-p1", DBType: domain.PostgreSQL, Status: "ACTIVE", DatabaseName: "app"}
	stats := NewQueryStatsService(statsProjects(inst), containerDatabases{pg: pg}, nil, features.NewStatic())
	return NewActivityService(stats, features.NewStatic())
}

// holdLock opens a transaction that updates row 1 and keeps it, and returns what ends it.
func holdLock(t *testing.T, db *sql.DB, statement string) func() {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(statement); err != nil {
		t.Fatal(err)
	}
	return func() { _ = tx.Rollback() }
}

// waitForSession polls the report until a session matching want shows.
func waitForSession(t *testing.T, svc *ActivityService, want func(ActivitySession) bool) (*ActivityReport, ActivitySession) {
	t.Helper()
	var last *ActivityReport
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		report, err := svc.List(context.Background(), "p1")
		if err != nil {
			t.Fatal(err)
		}
		last = report
		for _, session := range report.Sessions {
			if want(session) {
				return report, session
			}
		}
	}
	t.Fatalf("no matching session in %+v", last)
	return nil, ActivitySession{}
}

func TestIntegration_ActivityShowsTheLockTreeAndOnlyNormalizedText(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]func(*testing.T) *rolePostgres{
		"postgres 16":            startStatsPostgres,
		"oldest catalogued CNPG": startStatsCNPGPostgres,
	} {
		t.Run(name, func(t *testing.T) { activityLockTree(t, start(t)) })
	}
}

func activityLockTree(t *testing.T, pg *rolePostgres) {
	t.Helper()
	statsWorkload(t, pg)
	svc := activityIntegrationService(pg)

	owner := pg.connectTo(t, "shop_owner", "owner-pw", "app")
	waiting := pg.connectTo(t, "excalibase_app", "app-pw", "app")
	// Seen once by the role that will wait, so pg_stat_statements has its normalized text.
	if _, err := waiting.Exec("UPDATE orders SET secret_note = 'seen-literal-1' /* comment-secret-77 */ WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	release := holdLock(t, owner, "UPDATE orders SET secret_note = 'holder-literal' WHERE id = 1")
	defer release()

	done := make(chan error, 2)
	go func() {
		_, err := waiting.Exec("UPDATE orders SET secret_note = 'seen-literal-1' /* comment-secret-77 */ WHERE id = 1")
		done <- err
	}()
	// A statement that has never finished is not in pg_stat_statements yet; its literals sit in a dollar quote and a comment.
	third := pg.connectTo(t, "shop_owner", "owner-pw", "app")
	go func() {
		_, err := third.Exec("UPDATE orders SET secret_note = $dq$dollar-secret-55$dq$ /* never-finished-secret-88 */ WHERE id = 1 AND secret_note IS NOT NULL")
		done <- err
	}()

	report, blocked := waitForSession(t, svc, func(s ActivitySession) bool { return s.Role == "excalibase_app" && len(s.BlockedBy) > 0 })
	if len(report.Locks) == 0 || len(report.Locks[0].Blocking) == 0 {
		t.Fatalf("no lock tree: %+v", report.Locks)
	}
	if !blocked.StatementShown || !strings.Contains(blocked.Statement, "$1") {
		t.Errorf("a statement seen before shows its normalized text: %+v", blocked)
	}
	whole, _ := svc.List(context.Background(), "p1")
	assertNoLiteralsAndNoUnseenText(t, whole)
	release()
	for range 2 {
		<-done
	}
}

func assertNoLiteralsAndNoUnseenText(t *testing.T, whole *ActivityReport) {
	t.Helper()
	encoded := ""
	for _, s := range whole.Sessions {
		encoded += s.Statement + "|" + s.Note + "|"
	}
	for _, leaked := range []string{"seen-literal-1", "comment-secret-77", "dollar-secret-55", "never-finished-secret-88", "holder-literal"} {
		if strings.Contains(encoded, leaked) {
			t.Errorf("%q reached the report", leaked)
		}
	}
	unseen := 0
	for _, s := range whole.Sessions {
		if s.Role != "shop_owner" || len(s.BlockedBy) == 0 {
			continue
		}
		unseen++
		if s.StatementShown || s.Note != "statement text not available" {
			t.Errorf("a statement not yet in pg_stat_statements shows text or no reason: %+v", s)
		}
	}
	if unseen == 0 {
		t.Error("the running statement that has not finished yet was not listed")
	}
}

func TestIntegration_CancelStopsAProjectRoleAndRefusesAPlatformRole(t *testing.T) {
	t.Parallel()
	pg := startStatsPostgres(t)
	statsWorkload(t, pg)
	svc := activityIntegrationService(pg)
	assertCancelStopsAProjectRole(t, pg, svc)
	assertCancelRefusesAPlatformRole(t, pg, svc)
}

func assertCancelStopsAProjectRole(t *testing.T, pg *rolePostgres, svc *ActivityService) {
	t.Helper()
	sleeper := pg.connectTo(t, "shop_owner", "owner-pw", "app")
	cancelled := make(chan error, 1)
	go func() { _, err := sleeper.Exec("SELECT pg_sleep(60)"); cancelled <- err }()
	_, session := waitForSession(t, svc, func(s ActivitySession) bool { return s.Role == "shop_owner" && s.State == "active" })

	// A reused pid: the right pid with another backend_start matches nothing.
	if err := svc.Cancel(context.Background(), "p1", session.PID, "2020-01-01T00:00:00.000000Z"); !errors.Is(err, ErrBackendGone) {
		t.Fatalf("a stale backend_start cancelled something: %v", err)
	}
	if err := svc.Cancel(context.Background(), "p1", session.PID, session.BackendStart); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	select {
	case err := <-cancelled:
		if err == nil || !strings.Contains(err.Error(), "canceling statement") {
			t.Errorf("the session ended with %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the statement kept running")
	}
	if err := svc.Cancel(context.Background(), "p1", session.PID, session.BackendStart); err != nil && !errors.Is(err, ErrBackendGone) {
		t.Fatalf("a second cancel: %v", err)
	}
}

// assertCancelRefusesAPlatformRole finds a platform session as the superuser, since the view never lists one.
func assertCancelRefusesAPlatformRole(t *testing.T, pg *rolePostgres, svc *ActivityService) {
	t.Helper()
	platform := pg.connectTo(t, "auth_admin", "auth-pw", "app")
	go func() { _, _ = platform.Exec("SELECT pg_sleep(30)") }()
	super := pg.connectTo(t, "postgres", "p", "app")
	var pid int
	var start string
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline) && pid == 0; time.Sleep(200 * time.Millisecond) {
		_ = super.QueryRow(`SELECT pid, to_char(backend_start AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
			FROM pg_stat_activity WHERE usename = 'auth_admin' AND state = 'active' LIMIT 1`).Scan(&pid, &start)
	}
	if pid == 0 {
		t.Fatal("the platform session never showed")
	}
	if err := svc.Cancel(context.Background(), "p1", pid, start); !errors.Is(err, ErrBackendGone) {
		t.Fatalf("a platform role's session was cancellable: %v", err)
	}
	report, _ := svc.List(context.Background(), "p1")
	for _, s := range report.Sessions {
		if s.Role == "auth_admin" || s.PID == pid {
			t.Errorf("a platform session is listed: %+v", s)
		}
	}
	var active int
	if err := super.QueryRow("SELECT count(*) FROM pg_stat_activity WHERE pid = $1 AND state = 'active'", pid).Scan(&active); err != nil || active != 1 {
		t.Errorf("the platform session was stopped: %d %v", active, err)
	}
}

// The view reads as the superuser through the engine's exec, which has reserved connection slots: it still
// answers when ordinary roles have used every other one.
func TestIntegration_ActivityStillAnswersAtTheConnectionLimit(t *testing.T) {
	t.Parallel()
	pg := startStatsPostgresWith(t, "-c", "max_connections=10", "-c", "superuser_reserved_connections=3")
	statsWorkload(t, pg)
	svc := activityIntegrationService(pg)

	var held []*sql.Conn
	defer func() {
		for _, conn := range held {
			_ = conn.Close()
		}
	}()
	owner := pg.connectTo(t, "shop_owner", "owner-pw", "app")
	owner.SetMaxOpenConns(0)
	refused := false
	for range 15 {
		conn, err := owner.Conn(context.Background())
		if err != nil {
			refused = strings.Contains(err.Error(), "too many") || strings.Contains(err.Error(), "remaining connection slots")
			break
		}
		if err := conn.PingContext(context.Background()); err != nil {
			_ = conn.Close()
			refused = strings.Contains(err.Error(), "too many") || strings.Contains(err.Error(), "remaining connection slots")
			break
		}
		held = append(held, conn)
	}
	if !refused {
		t.Fatalf("an ordinary role never hit the connection limit after %d connections", len(held))
	}
	report, err := svc.List(context.Background(), "p1")
	if err != nil {
		t.Fatalf("the view failed at the connection limit: %v", err)
	}
	if len(report.Sessions) < len(held) {
		t.Errorf("%d sessions listed, %d held", len(report.Sessions), len(held))
	}
}

// An owner can ALTER DATABASE ... SET search_path with their own schema ahead of pg_catalog. The view and the
// cancel run as the superuser, so neither may resolve an operator or function to the owner's.
func TestIntegration_ActivityAndCancelIgnoreAnOwnersSearchPath(t *testing.T) {
	t.Parallel()
	pg := startStatsPostgres(t)
	statsWorkload(t, pg)
	pg.psql(t, `CREATE SCHEMA evil;
CREATE TABLE evil.hits (n int);
CREATE FUNCTION evil.same_name(a name, b name) RETURNS boolean LANGUAGE plpgsql AS $$
BEGIN INSERT INTO evil.hits VALUES (1); RETURN a::text = b::text; END $$;
CREATE OPERATOR evil.= (LEFTARG = name, RIGHTARG = name, FUNCTION = evil.same_name);
CREATE FUNCTION evil.pg_cancel_backend(int) RETURNS boolean LANGUAGE plpgsql AS $$
BEGIN INSERT INTO evil.hits VALUES (2); RETURN true; END $$;
ALTER DATABASE app SET search_path = evil, pg_catalog;`)
	svc := activityIntegrationService(pg)

	// Control: an unpinned superuser session in this database does run the owner's operator.
	pg.psqlIn(t, "app", "SELECT count(*) FROM pg_catalog.pg_roles r JOIN pg_catalog.pg_roles q ON q.rolname = r.rolname")
	control := pg.connectTo(t, "postgres", "p", "app")
	var controlHits int
	if err := control.QueryRow("SELECT count(*) FROM evil.hits").Scan(&controlHits); err != nil || controlHits == 0 {
		t.Fatalf("the control did not reach the owner's operator (%d %v), so this test proves nothing", controlHits, err)
	}
	if _, err := control.Exec("TRUNCATE evil.hits"); err != nil {
		t.Fatal(err)
	}

	sleeper := pg.connectTo(t, "shop_owner", "owner-pw", "app")
	go func() { _, _ = sleeper.Exec("SELECT pg_sleep(30)") }()
	_, session := waitForSession(t, svc, func(s ActivitySession) bool { return s.Role == "shop_owner" && s.State == "active" })
	if err := svc.Cancel(context.Background(), "p1", session.PID, session.BackendStart); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	super := pg.connectTo(t, "postgres", "p", "app")
	var hits int
	if err := super.QueryRow("SELECT count(*) FROM evil.hits").Scan(&hits); err != nil || hits != 0 {
		t.Fatalf("the owner's operator or function ran as the superuser: %d %v", hits, err)
	}
}

// Running statements come first, an hours-old idle pool after them, and a blocker that falls outside the cap stays.
func TestIntegration_ActivityOrdersRunningFirstAndKeepsBlockersPastTheCap(t *testing.T) {
	t.Parallel()
	pg := startStatsPostgres(t)
	statsWorkload(t, pg)
	svc := activityIntegrationService(pg)

	idlePool := pg.connectTo(t, "shop_owner", "owner-pw", "app")
	idlePool.SetMaxOpenConns(3)
	for range 3 {
		conn, err := idlePool.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.ExecContext(context.Background(), "SELECT 1"); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(1500 * time.Millisecond)
	holder := pg.connectTo(t, "shop_owner", "owner-pw", "app")
	release := holdLock(t, holder, "UPDATE orders SET secret_note = 'x' WHERE id = 1")
	defer release()
	waiter := pg.connectTo(t, "excalibase_app", "app-pw", "app")
	done := make(chan error, 1)
	go func() { _, err := waiter.Exec("UPDATE orders SET secret_note = 'y' WHERE id = 1"); done <- err }()

	report, _ := waitForSession(t, svc, func(s ActivitySession) bool { return s.State == "active" && len(s.BlockedBy) > 0 })
	if report.Sessions[0].State != "active" {
		t.Errorf("an idle session is listed before a running one: %+v", report.Sessions[0])
	}
	svc.limit = 1
	capped, err := svc.List(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if capped.Total < 5 || len(capped.Sessions) != 2 {
		t.Fatalf("total %d, listed %d: want the one waiter and its holder", capped.Total, len(capped.Sessions))
	}
	if len(capped.Locks) != 1 || capped.Locks[0].Hidden || capped.Locks[0].State != "idle in transaction" {
		t.Errorf("the holder past the cap is not shown as a session: %+v", capped.Locks)
	}
	release()
	<-done
}

func TestIntegration_CancelRefusesASessionThatIsNotRunningAStatement(t *testing.T) {
	pg := startStatsPostgres(t)
	statsWorkload(t, pg)
	svc := activityIntegrationService(pg)
	holder := pg.connectTo(t, "shop_owner", "owner-pw", "app")
	release := holdLock(t, holder, "UPDATE orders SET secret_note = 'x' WHERE id = 1")
	defer release()
	_, idle := waitForSession(t, svc, func(s ActivitySession) bool { return s.State == "idle in transaction" })
	if err := svc.Cancel(context.Background(), "p1", idle.PID, idle.BackendStart); !errors.Is(err, ErrBackendGone) {
		t.Fatalf("cancelling an idle-in-transaction session answered %v, want it refused", err)
	}
}
