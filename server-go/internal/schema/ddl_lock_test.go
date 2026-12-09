package schema

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

var postgresLockTimeout = &pq.Error{Code: "55P03", Message: "canceling statement due to lock timeout"}

func TestIsPostgresLockTimeout(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"lock timeout", postgresLockTimeout, true},
		{"wrapped", fmt.Errorf("commit: %w", postgresLockTimeout), true},
		{"NOWAIT is the user's own choice", &pq.Error{Code: "55P03", Message: "could not obtain lock on row in relation \"t\""}, false},
		{"another condition quoting the words", &pq.Error{Code: "40P01", Message: "deadlock detected after a lock timeout"}, false},
		{"statement timeout", &pq.Error{Code: "57014", Message: "canceling statement due to statement timeout"}, false},
		{"not postgres", errors.New("connection reset"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isPostgresLockTimeout(tc.err); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsMySQLLockTimeout(t *testing.T) {
	if !isMySQLLockTimeout(fmt.Errorf("exec: %w", &mysql.MySQLError{Number: 1205})) {
		t.Error("error 1205 is a lock wait timeout")
	}
	if isMySQLLockTimeout(&mysql.MySQLError{Number: 1062}) || isMySQLLockTimeout(errors.New("x")) {
		t.Error("only 1205 is a lock wait timeout")
	}
}

func TestSetsOwnLockTimeout(t *testing.T) {
	cases := []struct {
		query    string
		postgres bool
		mysql    bool
	}{
		{"ALTER TABLE t ADD COLUMN c int", false, false},
		{"SET LOCAL lock_timeout = '10s'; ALTER TABLE t ADD c int", true, false},
		{"set lock_timeout to 0", true, false},
		{"SELECT set_config('lock_timeout', '1s', true)", true, false},
		{"SHOW deadlock_timeout", false, false},
		{"SET SESSION lock_wait_timeout = 60", false, true},
		{"SET innodb_lock_wait_timeout = 60", false, true},
	}
	for _, tc := range cases {
		if got := setsOwnPostgresLockTimeout(tc.query); got != tc.postgres {
			t.Errorf("postgres %q: got %v, want %v", tc.query, got, tc.postgres)
		}
		if got := setsOwnMySQLLockTimeout(tc.query); got != tc.mysql {
			t.Errorf("mysql %q: got %v, want %v", tc.query, got, tc.mysql)
		}
	}
}

func lockTimedOut() QueryResult { return QueryResult{Error: "waited", lockTimedOut: true} }

func TestLockPolicyRetriesABoundedNumberOfTimes(t *testing.T) {
	policy := LockPolicy{Timeout: 5 * time.Second, Retries: 3}
	attempts := 0
	result := policy.run(context.Background(), true, "guide", func() QueryResult {
		attempts++
		return lockTimedOut()
	})
	if attempts != 4 {
		t.Errorf("attempts: got %d, want the first try and 3 retries", attempts)
	}
	for _, want := range []string{"busy", "lock timeout", "5s", "4"} {
		if !strings.Contains(result.Error, want) {
			t.Errorf("error %q does not say %q", result.Error, want)
		}
	}
	if result.Guide != "guide" {
		t.Errorf("guide: got %q", result.Guide)
	}
}

func TestLockPolicyStopsOnceItSucceeds(t *testing.T) {
	policy := LockPolicy{Timeout: time.Second, Retries: 3}
	attempts := 0
	result := policy.run(context.Background(), true, "guide", func() QueryResult {
		attempts++
		if attempts < 3 {
			return lockTimedOut()
		}
		return QueryResult{Command: "EXEC"}
	})
	if attempts != 3 || result.Error != "" || result.Command != "EXEC" {
		t.Errorf("attempts=%d result=%+v", attempts, result)
	}
}

func TestLockPolicyLeavesOtherFailuresAlone(t *testing.T) {
	attempts := 0
	result := LockPolicy{Timeout: time.Second, Retries: 3}.run(context.Background(), true, "guide", func() QueryResult {
		attempts++
		return QueryResult{Error: `syntax error at or near "selec"`}
	})
	if attempts != 1 || result.Error != `syntax error at or near "selec"` || result.Guide != "" {
		t.Errorf("attempts=%d result=%+v", attempts, result)
	}
}

func TestLockPolicyDoesNotRetryWhatTheCallerMarksUnsafe(t *testing.T) {
	attempts := 0
	result := LockPolicy{Timeout: time.Second, Retries: 3}.run(context.Background(), false, "guide", func() QueryResult {
		attempts++
		return lockTimedOut()
	})
	if attempts != 1 {
		t.Errorf("attempts: got %d, want 1", attempts)
	}
	if result.Error != "waited" || result.Guide != "guide" {
		t.Errorf("the original message stays and the guide is offered: %+v", result)
	}
}

func TestLockPolicyBacksOffBetweenRetriesAndStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	policy := LockPolicy{Timeout: time.Second, Retries: 3, Backoff: time.Hour}
	started := time.Now()
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	policy.run(ctx, true, "guide", func() QueryResult { attempts++; return lockTimedOut() })
	if attempts != 1 || time.Since(started) > 5*time.Second {
		t.Errorf("attempts=%d after %s: a cancelled call must not wait out its backoff", attempts, time.Since(started))
	}
}

func TestLockPolicyDefaults(t *testing.T) {
	policy := DefaultLockPolicy()
	if policy.Timeout != 5*time.Second || policy.Retries != 3 || policy.Backoff <= 0 {
		t.Errorf("got %+v", policy)
	}
}

func TestSafeToRunAgain(t *testing.T) {
	cases := map[string]bool{
		"ALTER TABLE t ADD COLUMN c int":                         true,
		"CREATE INDEX i ON t (c)":                                true,
		"INSERT INTO a VALUES (1); COMMIT; ALTER TABLE t DROP c": false,
		"begin; alter table t add c int; end":                    false,
		"ROLLBACK; ALTER TABLE t ADD c int":                      false,
		"CALL migrate_everything()":                              false,
		"DO $$ BEGIN PERFORM 1; END $$":                          false,
		"SAVEPOINT s; ALTER TABLE t ADD c int":                   false,
		"BEGIN; ALTER TABLE t ADD c int":                         false,
		"start transaction; alter table t add c int":             false,
		"SELECT starts FROM t":                                   true,
	}
	for script, want := range cases {
		if got := safeToRunAgain(script); got != want {
			t.Errorf("%q: got %v, want %v", script, got, want)
		}
	}
}

func TestLockPolicyRunExecGivesUpWithABusyErrorThatCarriesTheGuide(t *testing.T) {
	attempts := 0
	err := LockPolicy{Timeout: time.Second, Retries: 2}.runExec(context.Background(), true, "guide", isPostgresLockTimeout, func() error {
		attempts++
		return postgresLockTimeout
	})
	var busy *LockBusyError
	if !errors.As(err, &busy) {
		t.Fatalf("got %v, want a LockBusyError", err)
	}
	if attempts != 3 || !strings.Contains(busy.Message, "busy") || busy.Guide != "guide" {
		t.Errorf("attempts=%d busy=%+v", attempts, busy)
	}
	if !strings.Contains(err.Error(), "busy") || !strings.Contains(err.Error(), "Guide: guide") {
		t.Errorf("the error text names the guide: %q", err.Error())
	}
	var refusal *pq.Error
	if !errors.As(err, &refusal) {
		t.Error("the database's own error stays reachable")
	}
}

func TestLockPolicyRunExecWithoutRetryKeepsTheOwnMessageAndAddsTheGuide(t *testing.T) {
	attempts := 0
	err := LockPolicy{Timeout: time.Second, Retries: 2}.runExec(context.Background(), false, "guide", isPostgresLockTimeout, func() error {
		attempts++
		return postgresLockTimeout
	})
	var busy *LockBusyError
	if !errors.As(err, &busy) || attempts != 1 {
		t.Fatalf("attempts=%d err=%v", attempts, err)
	}
	if strings.Contains(busy.Message, "busy") || !strings.Contains(busy.Message, "lock timeout") || busy.Guide != "guide" {
		t.Errorf("got %+v", busy)
	}
}

func TestLockPolicyRunExecLeavesOtherFailuresAndSuccessAlone(t *testing.T) {
	syntax := &pq.Error{Code: "42601", Message: "syntax error"}
	attempts := 0
	err := LockPolicy{Timeout: time.Second, Retries: 2}.runExec(context.Background(), true, "guide", isPostgresLockTimeout, func() error {
		attempts++
		return syntax
	})
	if attempts != 1 || !errors.Is(err, syntax) {
		t.Errorf("attempts=%d err=%v", attempts, err)
	}
	var busy *LockBusyError
	if errors.As(err, &busy) {
		t.Error("only a lock timeout is a busy error")
	}
	if err := (LockPolicy{Retries: 2}).runExec(context.Background(), true, "guide", isPostgresLockTimeout, func() error { return nil }); err != nil {
		t.Errorf("success: got %v", err)
	}
}

func TestRetryableScriptPostgres(t *testing.T) {
	cases := map[string]bool{
		"ALTER TABLE t ADD COLUMN c int":                           true,
		"CREATE INDEX CONCURRENTLY i ON t (c)":                     false,
		"SET lock_timeout = '1s'; ALTER TABLE t ADD c int":         false,
		"CREATE TABLE a (id int); COMMIT; ALTER TABLE t ADD c int": false,
		"CALL migrate()": false,
	}
	for script, want := range cases {
		if got := retryablePostgresScript(script); got != want {
			t.Errorf("%q: got %v, want %v", script, got, want)
		}
	}
}

func TestMySQLLockWaitsSetsBothWaits(t *testing.T) {
	statement := mysqlLockWaits(LockPolicy{Timeout: 1500 * time.Millisecond})
	for _, want := range []string{"lock_wait_timeout = 2", "innodb_lock_wait_timeout = 2"} {
		if !strings.Contains(statement, want) {
			t.Errorf("%q does not set %q", statement, want)
		}
	}
}

func TestPostgresLockSetting(t *testing.T) {
	policy := LockPolicy{Timeout: 300 * time.Millisecond}
	cases := []struct {
		script string
		want   string
		set    bool
	}{
		{"ALTER TABLE t ADD COLUMN c int", "SET lock_timeout = 300", true},
		// A concurrent build waits for older transactions under lock_timeout;
		// cut short, it leaves an invalid index behind.
		{"CREATE INDEX CONCURRENTLY i ON t (c)", "SET lock_timeout = 0", true},
		{"SET lock_timeout = '1s'; ALTER TABLE t ADD c int", "", false},
		// The word in a comment, a string or a longer script keeps the limit.
		{"ALTER TABLE t ADD COLUMN c int; -- add the index concurrently later", "SET lock_timeout = 300", true},
		{"/* concurrently */ ALTER TABLE t ADD COLUMN c int", "SET lock_timeout = 300", true},
		{"COMMENT ON TABLE t IS 'build concurrently'", "SET lock_timeout = 300", true},
		{"CREATE INDEX CONCURRENTLY i ON t (c); ALTER TABLE t ADD COLUMN d int", "SET lock_timeout = 300", true},
		{"-- build it\nCREATE UNIQUE INDEX CONCURRENTLY i ON t (c);", "SET lock_timeout = 0", true},
		{"REINDEX INDEX CONCURRENTLY i", "SET lock_timeout = 0", true},
		{`CREATE INDEX i ON t ("concurrently")`, "SET lock_timeout = 300", true},
		{`CREATE INDEX "concurrently" ON t (c)`, "SET lock_timeout = 300", true},
		{"CREATE INDEX i ON t (c) WHERE d = $$concurrently$$", "SET lock_timeout = 300", true},
		{`CREATE INDEX i ON t (c) WHERE d = E''' OR e = 'concurrently'`, "SET lock_timeout = 300", true},
		{"DROP INDEX CONCURRENTLY IF EXISTS i", "SET lock_timeout = 0", true},
		{"REINDEX (VERBOSE) INDEX CONCURRENTLY i", "SET lock_timeout = 0", true},
		{"REINDEX (CONCURRENTLY) TABLE t", "SET lock_timeout = 0", true},
		{"REINDEX (CONCURRENTLY true, VERBOSE) INDEX i", "SET lock_timeout = 0", true},
		{"ALTER TABLE p DETACH PARTITION c CONCURRENTLY", "SET lock_timeout = 0", true},
		{"ALTER TABLE p DETACH PARTITION c", "SET lock_timeout = 300", true},
		{"ALTER TABLE IF EXISTS p DETACH PARTITION c CONCURRENTLY", "SET lock_timeout = 0", true},
		{"REINDEX (CONCURRENTLY false) INDEX i", "SET lock_timeout = 300", true},
		{"REINDEX (VERBOSE, CONCURRENTLY off) TABLE t", "SET lock_timeout = 300", true},
		{"REINDEX (CONCURRENTLY 0) INDEX i", "SET lock_timeout = 300", true},
		{"REINDEX (CONCURRENTLY 'false') INDEX i", "SET lock_timeout = 300", true},
		{"REINDEX (CONCURRENTLY true, CONCURRENTLY false) INDEX i", "SET lock_timeout = 300", true},
		{"REINDEX (CONCURRENTLY, CONCURRENTLY off) INDEX i", "SET lock_timeout = 300", true},
		{"REINDEX (CONCURRENTLY) INDEX i; ALTER TABLE t ADD c int", "SET lock_timeout = 300", true},
		{"REINDEX (CONCURRENTLY on) INDEX i", "SET lock_timeout = 0", true},
		{"REINDEX (CONCURRENTLY, CONCURRENTLY/**/false) INDEX i", "SET lock_timeout = 300", true},
		{`REINDEX (CONCURRENTLY, "concurrently" false) INDEX i`, "SET lock_timeout = 300", true},
		{"REINDEX (VERBOSE, CONCURRENTLY) INDEX i", "SET lock_timeout = 0", true},
		// A "--" inside a quoted name is not a comment: the ALTER after it keeps the limit.
		{`REFRESH MATERIALIZED VIEW CONCURRENTLY "mv--x"; ALTER TABLE big ADD COLUMN c int`, "SET lock_timeout = 300", true},
		{`CREATE INDEX CONCURRENTLY "i--x" ON t (c); ALTER TABLE t ADD COLUMN d int`, "SET lock_timeout = 300", true},
	}
	for _, tc := range cases {
		got, set := policy.postgresLockSetting(tc.script)
		if got != tc.want || set != tc.set {
			t.Errorf("%q: got (%q, %v), want (%q, %v)", tc.script, got, set, tc.want, tc.set)
		}
	}
}

// A lock timeout of 0 is no limit in Postgres, so the policy never sends one.
func TestPostgresLockMillisIsNeverZero(t *testing.T) {
	cases := map[time.Duration]int64{0: 1, 500 * time.Microsecond: 1, 300 * time.Millisecond: 300}
	for timeout, want := range cases {
		if got := (LockPolicy{Timeout: timeout}).postgresLockMillis(); got != want {
			t.Errorf("%s: got %d, want %d", timeout, got, want)
		}
	}
}

func TestHasTransactionControl(t *testing.T) {
	for script, want := range map[string]bool{
		"CREATE TABLE a (id int); COMMIT":             true,
		"begin; create table a (id int); end":         true,
		"CREATE TABLE a (id int);\nROLLBACK;":         true,
		"SAVEPOINT s; DROP TABLE a; ROLLBACK TO s":    true,
		"START TRANSACTION; SELECT 1":                 true,
		"ABORT":                                       true,
		"RELEASE SAVEPOINT s":                         true,
		"/* a */ -- b\n COMMIT":                       true,
		"SELECT CASE WHEN a THEN 1 ELSE 2 END FROM t": false,
		"INSERT INTO t VALUES ('commit; begin')":      false,
		"-- commit;\nCREATE TABLE a (id int)":         false,
		"CREATE FUNCTION f() RETURNS int AS $$ BEGIN RETURN 1; END; $$ LANGUAGE plpgsql": false,
		"CREATE TABLE endings (begin_at int)":                                            false,
		"DO $body$ BEGIN PERFORM 1; COMMIT; END $body$":                                  false,
	} {
		if got := HasTransactionControl(script); got != want {
			t.Errorf("%q: got %v want %v", script, got, want)
		}
	}
}

// Postgres reads a script once, left to right, so a quote inside a dollar body, an identifier or an
// E-string must not open a string that swallows a real COMMIT.
func TestHasTransactionControlLexesLikePostgres(t *testing.T) {
	for name, tc := range map[string]struct {
		script string
		want   bool
	}{
		"quote inside a dollar body":       {"COMMENT ON TABLE t IS $$it's$$; COMMIT; COMMENT ON COLUMN t.a IS 'x';", true},
		"quote inside an identifier":       {`CREATE TABLE "it's" (id int); COMMIT; SELECT 'x'`, true},
		"escaped quote in an E-string":     {`SELECT E'a\'b'; COMMIT; SELECT 'c'`, true},
		"lowercase e-string":               {`select e'a\'b'; commit; select 'c'`, true},
		"backslash ends a plain string":    {`SELECT 'a\'; COMMIT; SELECT 'c'`, true},
		"doubled quote in a string":        {`SELECT 'it''s'; COMMIT`, true},
		"doubled quote in an identifier":   {`CREATE TABLE "a""b" (id int); COMMIT`, true},
		"commit after a nested comment":    {"/* a /* b */ c */ COMMIT", true},
		"tagged dollar body":               {"SELECT $a$ ; $$ ; $a$; COMMIT", true},
		"dollar sign inside an identifier": {"SELECT a$b$c; COMMIT", true},
		"parameter is not a dollar quote":  {"SELECT $1; COMMIT; SELECT $2", true},
		"commit hidden in nested comment":  {"/* a /* b */ ; commit; */ SELECT 1", false},
		"semicolon in a quoted identifier": {`CREATE TABLE "x;commit" (id int)`, false},
		"commit text in a dollar body":     {"SELECT $$ ; commit; $$", false},
		"commit text in an E-string":       {`SELECT E'\'; commit; '`, false},
		"unclosed dollar body":             {"SELECT $$ ; commit", false},
		"sql-standard function body": {
			"CREATE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; END;", false},
		"atomic body then commit": {
			"CREATE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; SELECT 2; END; COMMIT", true},
		"atomic body with case": {
			"CREATE PROCEDURE p() LANGUAGE sql BEGIN ATOMIC SELECT CASE WHEN true THEN 1 END; END; SELECT 1", false},
		"end with no atomic body": {"SELECT 1; END", true},
	} {
		if got := HasTransactionControl(tc.script); got != tc.want {
			t.Errorf("%s: %q: got %v want %v", name, tc.script, got, tc.want)
		}
	}
}
