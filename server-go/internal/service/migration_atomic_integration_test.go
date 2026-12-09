//go:build integration

package service

import (
	"errors"
	"testing"
)

func (e guardEnv) tableExists(t *testing.T, table string) bool {
	t.Helper()
	var found bool
	if err := e.app.QueryRow("SELECT to_regclass($1) IS NOT NULL", table).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

func TestApplyMigration_ADoBlockThatCommitsThenFailsKeepsNothing(t *testing.T) {
	env := newGuardEnv(t)
	if _, err := env.app.Exec("CREATE TABLE t (n int)"); err != nil {
		t.Fatal(err)
	}
	rec, err := env.apply(t, "V5", "DO $$ BEGIN INSERT INTO t VALUES (1); COMMIT; PERFORM 1/0; END $$")
	if err != nil || rec.Status != "FAILED" {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
	if n := env.rowCount(t, "t"); n != 0 {
		t.Fatalf("%d rows stayed from a FAILED version, which is free to run again", n)
	}
}

func TestApplyMigration_ACallOfAProcedureThatCommitsIsAtomic(t *testing.T) {
	env := newGuardEnv(t)
	if _, err := env.app.Exec("CREATE TABLE t (n int); CREATE PROCEDURE pc() LANGUAGE plpgsql AS $$ BEGIN INSERT INTO t VALUES (1); COMMIT; PERFORM 1/0; END $$"); err != nil {
		t.Fatal(err)
	}
	rec, err := env.apply(t, "V1", "CALL pc()")
	if err != nil || rec.Status != "FAILED" {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
	if n := env.rowCount(t, "t"); n != 0 {
		t.Fatalf("%d rows stayed from a FAILED version", n)
	}
}

func TestApplyMigration_ARoleThatTurnsStandardConformingStringsOffDoesNotHideACommit(t *testing.T) {
	env := newGuardEnv(t)
	if _, err := env.app.Exec("ALTER ROLE excalibase_app SET standard_conforming_strings = off"); err != nil {
		t.Fatal(err)
	}
	rec, err := env.apply(t, "V2", "CREATE TABLE s (id int);\nSELECT 'a\\'' ; COMMIT; --'\n;SELECT 1/0")
	if err != nil || rec.Status != "FAILED" {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
	if env.tableExists(t, "s") {
		t.Fatal("a COMMIT the scanner did not see kept part of a FAILED version")
	}
}

func TestApplyMigration_AStatementThatCannotRunInATransactionIsRefusedAndRunsNothing(t *testing.T) {
	env := newGuardEnv(t)
	for _, script := range []string{"CREATE TABLE c (id int); CREATE INDEX CONCURRENTLY i ON c (id)", "CREATE TABLE c (id int); VACUUM"} {
		if _, err := env.apply(t, "V1", script); !errors.Is(err, ErrMigrationInvalid) {
			t.Fatalf("%q: err = %v, want ErrMigrationInvalid", script, err)
		}
		if env.tableExists(t, "c") {
			t.Fatalf("%q: a refused script ran", script)
		}
	}
}

func TestApplyMigration_AVersionedScriptStillAppliesAsOneTransaction(t *testing.T) {
	env := newGuardEnv(t)
	rec, err := env.apply(t, "V1", "CREATE TABLE a (id int); CREATE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; END; INSERT INTO a VALUES (f())")
	if err != nil || rec.Status != "APPLIED" || env.rowCount(t, "a") != 1 {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
}
