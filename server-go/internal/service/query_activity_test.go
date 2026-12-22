package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

const activityAnswer = `{"total":3,"sessions":[{"pid":10,"backendStart":"2026-12-08T10:00:00.123456Z","role":"shop_owner","state":"active","waitEventType":"Lock","waitEvent":"transactionid","durationMs":1500.7,"blockedBy":[9],"statement":"UPDATE orders SET note = $1 /* card 4111 */ WHERE id = $2"},{"pid":9,"backendStart":"2026-12-08T09:00:00.000001Z","role":"excalibase_app","state":"idle in transaction","durationMs":90000,"blockedBy":[],"statement":null},{"pid":8,"backendStart":"2026-12-08T09:30:00.000001Z","role":"shop_owner","state":"active","durationMs":5,"blockedBy":[],"statement":"CREATE ROLE x PASSWORD 'p'"}]}`

func activityService(dbs *fakeStatsDatabases) *ActivityService {
	stats := NewQueryStatsService(statsProjects(pgStatsProject(), mysqlStatsProject()), dbs, nil, features.NewStatic())
	return NewActivityService(stats, features.NewStatic())
}

func TestActivity_ShowsNormalizedTextOrSaysThereIsNone(t *testing.T) {
	dbs := &fakeStatsDatabases{output: activityAnswer}
	report, err := activityService(dbs).List(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if report.Total != 3 || len(report.Sessions) != 3 {
		t.Fatalf("sessions %+v", report.Sessions)
	}
	first := report.Sessions[0]
	if !first.StatementShown || strings.Contains(first.Statement, "4111") || first.DurationMs != 1500 || first.WaitEvent != "transactionid" {
		t.Errorf("first session: %+v", first)
	}
	for _, session := range report.Sessions[1:] {
		if session.StatementShown || session.Statement != "" || session.Note != "statement text not available" {
			t.Errorf("pid %d shows text or no reason: %+v", session.PID, session)
		}
	}
	if len(report.Locks) != 1 || report.Locks[0].PID != 9 || report.Locks[0].Blocking[0].PID != 10 {
		t.Errorf("lock tree %+v", report.Locks)
	}
	assertActivityScript(t, dbs.lastSQL(t))
}

func assertActivityScript(t *testing.T, sql string) {
	t.Helper()
	for _, want := range []string{"pg_blocking_pids", "wait_event_type = 'Lock'", "LIMIT 200", "pg_stat_statements", "query_id", "a.datid = (SELECT d.oid"} {
		if !strings.Contains(sql, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	for _, want := range []string{"ORDER BY rank, duration_ms", "WITH RECURSIVE base", "listed(pid)", "idle in transaction%"} {
		if !strings.Contains(sql, want) {
			t.Errorf("the script lacks %q (order active first, keep blockers past the cap)", want)
		}
	}
	// The one allowed read of a.query is the platform-marker test in the WHERE
	// clause (EXC-1082): a yes or no, never a value that is selected.
	otherwise := strings.ReplaceAll(sql, notPlatformStatement("a.query"), "")
	if strings.Contains(otherwise, "a.query,") || strings.Contains(otherwise, "a.query ") {
		t.Error("the live statement text of pg_stat_activity must never be selected")
	}
}

func TestActivity_RefusesMySQL(t *testing.T) {
	if _, err := activityService(&fakeStatsDatabases{}).List(context.Background(), "m1"); !errors.Is(err, ErrActivityPostgresOnly) {
		t.Fatalf("got %v", err)
	}
	if err := activityService(&fakeStatsDatabases{}).Cancel(context.Background(), "m1", 5, "2026-12-08T10:00:00.123456Z"); !errors.Is(err, ErrActivityPostgresOnly) {
		t.Fatalf("got %v", err)
	}
}

func TestCancel_OneStatementThatChecksEveryIdentityThing(t *testing.T) {
	dbs := &fakeStatsDatabases{output: "1"}
	if err := activityService(dbs).Cancel(context.Background(), "p1", 4242, "2026-12-08T10:00:00.123456Z"); err != nil {
		t.Fatal(err)
	}
	sql := dbs.lastSQL(t)
	for _, want := range []string{"pg_cancel_backend(a.pid)", "a.pid = 4242", "a.backend_start = '2026-12-08T10:00:00.123456Z'::timestamptz",
		"a.datid = (SELECT d.oid", "a.backend_type = 'client backend'", "a.state = 'active'", "NOT r.rolsuper", "NOT r.rolreplication"} {
		if !strings.Contains(sql, want) {
			t.Errorf("the cancel lacks %q:\n%s", want, sql)
		}
	}
	if strings.Contains(sql, "pg_terminate_backend") {
		t.Error("cancel must never terminate")
	}
	for _, platform := range []string{"auth_admin", "excalibase_scheduler", "cdc_watcher"} {
		if !strings.Contains(sql, "'"+platform+"'") {
			t.Errorf("the platform role %s is not excluded", platform)
		}
	}
}

func TestCancel_NothingMatchedIsGone(t *testing.T) {
	if err := activityService(&fakeStatsDatabases{output: "0"}).Cancel(context.Background(), "p1", 4242, "2026-12-08T10:00:00.123456Z"); !errors.Is(err, ErrBackendGone) {
		t.Fatalf("got %v", err)
	}
}

func TestCancel_RefusesAnythingThatIsNotAListedSession(t *testing.T) {
	dbs := &fakeStatsDatabases{output: "1"}
	svc := activityService(dbs)
	for _, tc := range []struct {
		pid   int
		start string
	}{
		{0, "2026-12-08T10:00:00.123456Z"}, {-1, "2026-12-08T10:00:00.123456Z"},
		{5, ""}, {5, "now()"}, {5, "2026-12-08T10:00:00Z"}, {5, "2026-12-08T10:00:00.123456Z'; DROP TABLE x; --"},
	} {
		if err := svc.Cancel(context.Background(), "p1", tc.pid, tc.start); !errors.Is(err, ErrCancelInput) {
			t.Errorf("pid %d start %q: got %v", tc.pid, tc.start, err)
		}
	}
	if len(dbs.commands) != 0 {
		t.Errorf("a refused request ran %d commands", len(dbs.commands))
	}
}

func TestActivity_AnIdleSessionsTextIsLabelledAsItsLastStatement(t *testing.T) {
	answer := `{"total":2,"sessions":[` +
		`{"pid":1,"backendStart":"2026-12-08T10:00:00.123456Z","role":"a","state":"active","durationMs":5,"blockedBy":[],"statement":"SELECT $1"},` +
		`{"pid":2,"backendStart":"2026-12-08T10:00:00.123456Z","role":"a","state":"idle","durationMs":5,"blockedBy":[],"statement":"SELECT $1 FROM t"}]}`
	report, err := activityService(&fakeStatsDatabases{output: answer}).List(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if report.Sessions[0].LastStatement || !report.Sessions[1].LastStatement {
		t.Errorf("last-statement flags: %+v", report.Sessions)
	}
}
