package service

import (
	"context"
	"fmt"
	"io"

	"testing"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/migrationcheck"
)

// EXC-969: a migration is read in the dialect of the project's database.
func TestMigrationEngineFollowsTheDatabaseType(t *testing.T) {
	for dbType, want := range map[domain.DatabaseType]migrationcheck.Engine{
		domain.PostgreSQL: migrationcheck.Postgres,
		domain.MySQL:      migrationcheck.MySQL,
		"":                migrationcheck.Postgres,
	} {
		if got := migrationEngine(dbType); got != want {
			t.Errorf("%q read as %q, want %q", dbType, got, want)
		}
	}
}

func TestMigrationAdviceFlagsAndOffersTheSafeVersion(t *testing.T) {
	cases := map[string]struct {
		dbType domain.DatabaseType
		sql    string
		code   string
		safe   string
	}{
		"postgres index": {domain.PostgreSQL, "CREATE INDEX i ON t (a)", migrationcheck.CodeIndexLocksWrites, "CREATE INDEX CONCURRENTLY i ON t (a)"},
		"mysql alter":    {domain.MySQL, "ALTER TABLE t ADD COLUMN a int", migrationcheck.CodeMySQLNoAlgorithm, "ALTER TABLE t ADD COLUMN a int, ALGORITHM=INSTANT"},
	}
	for name, tc := range cases {
		advice, safe := migrationAdvice(tc.dbType, tc.sql, false)
		if len(advice) != 1 || advice[0].Code != tc.code || advice[0].Statement != 1 || safe != tc.safe {
			t.Errorf("%s: advice=%+v safe=%q", name, advice, safe)
		}
	}
}

func TestMigrationAdviceIsEmptyForASafeScript(t *testing.T) {
	if advice, safe := migrationAdvice(domain.PostgreSQL, "CREATE TABLE t (a int)", false); len(advice) != 0 || safe != "" {
		t.Errorf("advice=%+v safe=%q", advice, safe)
	}
}

// EXC-973: a migration's bulk UPDATE carries the batched backfill's request only when that helper is on.
func TestMigrationAdviceOffersTheBackfillOnlyWhenAskedTo(t *testing.T) {
	const update = "UPDATE orders SET a = 1 WHERE a IS NULL"
	if advice, _ := migrationAdvice(domain.PostgreSQL, update, true); len(advice) != 1 || advice[0].Backfill == nil || advice[0].Backfill.SQL != update {
		t.Errorf("on: %+v", advice)
	}
	if advice, _ := migrationAdvice(domain.PostgreSQL, update, false); len(advice) != 1 || advice[0].Backfill != nil {
		t.Errorf("off: %+v", advice)
	}
	if advice, _ := migrationAdvice(domain.MySQL, "UPDATE orders SET a = 1", true); len(advice) != 1 || advice[0].Backfill == nil {
		t.Errorf("mysql on: %+v", advice)
	}
}

func TestMigrationServiceAsksWhetherBackfillsAreOn(t *testing.T) {
	svc := &MigrationService{}
	if svc.backfillOffered() {
		t.Error("offered with nothing wired")
	}
	on := true
	svc.WithBackfillOffer(func() bool { return on })
	if !svc.backfillOffered() {
		t.Error("not offered while on")
	}
	on = false
	if svc.backfillOffered() {
		t.Error("still offered once off")
	}
}

// EXC-973: the answer to a migration that applied is the plain warning, never an offer to run the statement again, and
// carries no rewritten script to run again either. The offer stays only when the server reported the error and the script
// is one statement: a lost connection may have landed, and a script of several statements may be partly applied.
func TestFinalAdvice_SuccessHasNoOfferAndNoScriptToRunAgain(t *testing.T) {
	advice, safe := adviceAfterRunOf(domain.PostgreSQL, bulkUpdate, nil)
	if len(advice) != 1 || advice[0].Backfill != nil || advice[0].Message == "" || safe != "" {
		t.Errorf("after a success: advice=%+v safe=%q", advice, safe)
	}
}

const bulkUpdate = "UPDATE accounts SET status = 'closed'"

func TestFinalAdvice_ALockTimeoutKeepsTheOffer(t *testing.T) {
	timeout := &pq.Error{Code: "55P03", Message: "canceling statement due to lock timeout"}
	advice, safe := adviceAfterRunOf(domain.PostgreSQL, bulkUpdate, fmt.Errorf("exec: %w", timeout))
	if len(advice) != 1 || advice[0].Backfill == nil || advice[0].Backfill.SQL != bulkUpdate || safe != migrationcheck.SafeScript(bulkUpdate, advice) {
		t.Errorf("after a lock timeout: %+v safe=%q", advice, safe)
	}
}

func TestFinalAdvice_ALostConnectionMayHaveLandedSoNoOffer(t *testing.T) {
	for _, dbType := range []domain.DatabaseType{domain.PostgreSQL, domain.MySQL} {
		advice, safe := adviceAfterRunOf(dbType, bulkUpdate, io.ErrUnexpectedEOF)
		if len(advice) != 1 || advice[0].Backfill != nil || safe != "" {
			t.Errorf("%s after a lost connection: advice=%+v safe=%q", dbType, advice, safe)
		}
	}
}

func TestFinalAdvice_ACancelledRunGetsNoOffer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	advice, _ := migrationAdvice(domain.PostgreSQL, bulkUpdate, true)
	settled, _ := finalAdvice(ctx, domain.PostgreSQL, bulkUpdate, advice, &pq.Error{Code: "57014", Message: "canceling statement due to user request"})
	if len(settled) != 1 || settled[0].Backfill != nil {
		t.Errorf("after a cancelled run: %+v", settled)
	}
}

func TestFinalAdvice_AScriptOfSeveralStatementsGetsNoOfferEvenOnAServerError(t *testing.T) {
	cases := map[domain.DatabaseType]string{
		domain.PostgreSQL: "BEGIN; UPDATE accounts SET status = 'closed'; COMMIT; UPDATE accounts SET kind = 'x'",
		domain.MySQL:      "CREATE TABLE x (a int); UPDATE accounts SET status = 'closed'",
	}
	for dbType, script := range cases {
		advice, safe := adviceAfterRunOf(dbType, script, &pq.Error{Code: "55P03", Message: "lock timeout"})
		for _, finding := range advice {
			if finding.Backfill != nil {
				t.Errorf("%s: offered after a script that may be partly applied: %+v", dbType, finding)
			}
		}
		if safe != "" {
			t.Errorf("%s: kept the rewritten script %q", dbType, safe)
		}
	}
}

// A rewritten script without a bulk change stays after a success: an index built CONCURRENTLY is a version for the next run.
func TestFinalAdvice_ASafeRewriteOfDDLStaysAfterASuccess(t *testing.T) {
	_, safe := adviceAfterRunOf(domain.PostgreSQL, "CREATE INDEX i ON t (a)", nil)
	if safe != "CREATE INDEX CONCURRENTLY i ON t (a)" {
		t.Errorf("safe = %q", safe)
	}
}

// adviceAfterRunOf reads sql with the backfill on, then settles it for the outcome, as ApplyMigration does.
func adviceAfterRunOf(dbType domain.DatabaseType, sql string, execErr error) ([]migrationcheck.Finding, string) {
	advice, _ := migrationAdvice(dbType, sql, true)
	return finalAdvice(context.Background(), dbType, sql, advice, execErr)
}
