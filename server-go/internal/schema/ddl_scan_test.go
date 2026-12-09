package schema

import "testing"

func TestHasTransactionControlTwoPhaseCommit(t *testing.T) {
	for script, want := range map[string]bool{
		"CREATE TABLE a (id int); PREPARE TRANSACTION 'x'": true,
		"prepare transaction 'x'":                          true,
		"COMMIT PREPARED 'x'":                              true,
		"ROLLBACK PREPARED 'x'":                            true,
		"PREPARE q AS SELECT 1; EXECUTE q":                 false,
	} {
		if got := HasTransactionControl(script); got != want {
			t.Errorf("%q: got %v want %v", script, got, want)
		}
	}
}

// BEGIN ATOMIC only opens a body in a CREATE FUNCTION/PROCEDURE, outside parentheses; elsewhere "begin atomic" are two names.
func TestHasTransactionControlAtomicIsCountedOnlyInARoutine(t *testing.T) {
	for name, tc := range map[string]struct {
		script string
		want   bool
	}{
		"column begin of type atomic then END": {"CREATE DOMAIN atomic AS int; CREATE TABLE t (begin atomic); END; SELECT 1/0;", true},
		"routine argument named begin":         {"CREATE FUNCTION f(begin atomic) RETURNS int LANGUAGE sql AS 'select 1'; END", true},
		"or replace routine body":              {"CREATE OR REPLACE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; END; SELECT 1", false},
		"procedure body":                       {"CREATE PROCEDURE p() LANGUAGE sql BEGIN ATOMIC SELECT 1; END", false},
		"select aliases":                       {"SELECT 1 AS begin atomic; END", true},
	} {
		if got := HasTransactionControl(tc.script); got != tc.want {
			t.Errorf("%s: %q: got %v want %v", name, tc.script, got, tc.want)
		}
	}
}

func TestOutsideTransaction(t *testing.T) {
	for script, want := range map[string]bool{
		"CREATE INDEX CONCURRENTLY i ON t (a)":              true,
		"create unique index concurrently i on t (a)":       true,
		"DROP INDEX CONCURRENTLY i":                         true,
		"REINDEX INDEX CONCURRENTLY i":                      true,
		"REFRESH MATERIALIZED VIEW CONCURRENTLY v":          false,
		"CREATE TABLE concurrently (id int)":                false,
		"ALTER TABLE p DETACH PARTITION c CONCURRENTLY":     true,
		"SELECT 1; VACUUM t":                                true,
		"vacuum (analyze) t":                                true,
		"CREATE DATABASE d":                                 true,
		"DROP TABLESPACE s":                                 true,
		"ALTER SYSTEM SET work_mem = '1MB'":                 true,
		"REINDEX DATABASE d":                                true,
		"CREATE TABLE a (id int); CREATE INDEX i ON a (id)": false,
		"SELECT 'vacuum; concurrently'":                     false,
		"-- vacuum\nSELECT 1":                               false,
		"CREATE TABLE vacuums (id int)":                     false,
	} {
		if got := OutsideTransaction(script) != ""; got != want {
			t.Errorf("%q: got %v want %v", script, got, want)
		}
	}
}

func TestIsSingleConcurrentStatementUsesTheScanner(t *testing.T) {
	for script, want := range map[string]bool{
		"CREATE INDEX CONCURRENTLY i ON t (a)":                                             true,
		"create unique index concurrently u on t (email);":                                 true,
		`REFRESH MATERIALIZED VIEW CONCURRENTLY "mv--x"; ALTER TABLE big ADD COLUMN c int`: false,
		"REFRESH MATERIALIZED VIEW CONCURRENTLY v":                                         false,
		"CREATE INDEX CONCURRENTLY i ON t (a); SELECT 1":                                   false,
	} {
		if got := IsSingleConcurrentStatement(script); got != want {
			t.Errorf("%q: got %v want %v", script, got, want)
		}
	}
}

func TestConcurrentBuildIfNotExists(t *testing.T) {
	if !ConcurrentBuildIfNotExists("CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS u ON t (email)") {
		t.Error("IF NOT EXISTS on a concurrent build must be seen")
	}
	if ConcurrentBuildIfNotExists("CREATE INDEX CONCURRENTLY u ON t (email)") {
		t.Error("a plain concurrent build has no IF NOT EXISTS")
	}
}
