//go:build integration

package service

import (
	"strings"
	"testing"
	"time"
)

// The plan's statement_timeout is a default of every session of the project's
// role: it cut a customer migration at 15 s on staging.
func (e guardEnv) planLimit(t *testing.T, alterRole string) {
	t.Helper()
	if _, err := e.app.Exec(alterRole); err != nil {
		t.Fatal(err)
	}
}

func TestApplyMigration_RunsPastThePlansStatementLimit(t *testing.T) {
	t.Parallel()
	env := newGuardEnv(t)
	env.planLimit(t, "ALTER ROLE excalibase_app SET statement_timeout = '1s'")
	env.svc.statementTimeout = 10 * time.Second
	for _, tc := range []struct{ name, version string }{{"versioned", "V1"}, {"unversioned", ""}} {
		rec, err := env.apply(t, tc.version, "SELECT pg_sleep(2); CREATE TABLE IF NOT EXISTS done_"+tc.name+" (id int)")
		if err != nil || rec.Status != "APPLIED" {
			t.Fatalf("%s: rec=%+v err=%v", tc.name, rec, err)
		}
		if !env.tableExists(t, "done_"+tc.name) {
			t.Fatalf("%s: the migration did not run to the end", tc.name)
		}
	}
}

func TestApplyMigration_ACutMigrationSaysWhichLimitAndWhatToDo(t *testing.T) {
	t.Parallel()
	env := newGuardEnv(t)
	env.planLimit(t, "ALTER ROLE excalibase_app SET statement_timeout = '30s'")
	env.svc.statementTimeout = time.Second
	for _, tc := range []struct{ name, version string }{{"versioned", "V1"}, {"unversioned", ""}} {
		rec, err := env.apply(t, tc.version, "SELECT pg_sleep(3); CREATE TABLE cut_"+tc.name+" (id int)")
		if err != nil || rec.Status != "FAILED" {
			t.Fatalf("%s: rec=%+v err=%v", tc.name, rec, err)
		}
		want := "This statement ran longer than 1 second and was stopped. Split it into smaller steps or run it from your own SQL client."
		if rec.ErrorMessage != want || rec.Output != want {
			t.Errorf("%s: error %q output %q, want %q", tc.name, rec.ErrorMessage, rec.Output, want)
		}
		if strings.Contains(rec.ErrorMessage, "pq:") || env.tableExists(t, "cut_"+tc.name) && tc.version != "" {
			t.Errorf("%s: raw driver text or a half-applied versioned script", tc.name)
		}
	}
}
