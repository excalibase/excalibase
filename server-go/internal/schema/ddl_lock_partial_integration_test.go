//go:build integration

package schema

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

const committedThenLocked = "INSERT INTO audit_log VALUES (1); COMMIT; ALTER TABLE widgets ADD COLUMN nickname text"

func partialCommitFixture(t *testing.T) (*sql.DB, *Introspector, func()) {
	superDB, appDB, cleanup := setupPG(t)
	ownedTable(t, appDB)
	if _, err := appDB.Exec("CREATE TABLE audit_log (n int)"); err != nil {
		t.Fatal(err)
	}
	release := holdWidgetsLock(t, superDB)
	policy := LockPolicy{Timeout: 200 * time.Millisecond, Retries: 2, Backoff: 10 * time.Millisecond}
	return appDB, NewIntrospector().WithLockPolicy(policy), func() { release(); cleanup() }
}

func auditRows(t *testing.T, appDB *sql.DB) int {
	var rows int
	if err := appDB.QueryRow("SELECT count(*) FROM audit_log").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestAScriptThatCommitsItselfIsNotRetriedByQuery(t *testing.T) {
	t.Parallel()
	appDB, introspector, cleanup := partialCommitFixture(t)
	defer cleanup()
	// The pool's startup lock_timeout, which is what applies after the script's own COMMIT.
	appDB.SetMaxOpenConns(1)
	if _, err := appDB.Exec("SET lock_timeout = '200ms'"); err != nil {
		t.Fatal(err)
	}
	result := introspector.ExecuteQuery(context.Background(), appDB, committedThenLocked)
	if result.Error == "" {
		t.Fatal("expected the lock timeout to fail the script")
	}
	if rows := auditRows(t, appDB); rows != 1 {
		t.Fatalf("the committed insert ran %d times, want 1", rows)
	}
	if strings.Contains(result.Error, "was not applied") {
		t.Fatalf("the message claims nothing was applied: %q", result.Error)
	}
}

func TestAScriptThatCommitsItselfIsNotRetriedByDDL(t *testing.T) {
	t.Parallel()
	appDB, introspector, cleanup := partialCommitFixture(t)
	defer cleanup()
	result := introspector.ExecuteDDL(context.Background(), appDB, committedThenLocked)
	if result.Success {
		t.Fatal("expected the lock timeout to fail the script")
	}
	if rows := auditRows(t, appDB); rows != 1 {
		t.Fatalf("the committed insert ran %d times, want 1", rows)
	}
}
