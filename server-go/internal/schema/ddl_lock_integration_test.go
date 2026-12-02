//go:build integration

package schema

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

const addColumn = "ALTER TABLE widgets ADD COLUMN nickname text"

var quickPolicy = LockPolicy{Timeout: 300 * time.Millisecond, Retries: 2, Backoff: 20 * time.Millisecond}

// holdWidgetsLock keeps widgets locked, as live traffic in a long transaction would.
func holdWidgetsLock(t *testing.T, superDB *sql.DB) (release func()) {
	t.Helper()
	tx, err := superDB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("LOCK TABLE widgets IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	released := false
	release = func() {
		if !released {
			released = true
			_ = tx.Rollback()
		}
	}
	t.Cleanup(release)
	return release
}

// ownedTable is a table the app role owns, as a customer's own tables are:
// it may alter it, which the fixture's superuser-owned tables do not allow.
func ownedTable(t *testing.T, appDB *sql.DB) {
	t.Helper()
	if _, err := appDB.Exec("CREATE TABLE widgets (id int PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
}

func hasColumn(t *testing.T, db *sql.DB, column string) bool {
	t.Helper()
	var count int
	err := db.QueryRow("SELECT count(*) FROM information_schema.columns WHERE table_name = 'widgets' AND column_name = $1", column).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count == 1
}

func TestIntegration_ExecuteQuery_DDLBehindALockFailsFast(t *testing.T) {
	superDB, appDB, cleanup := setupPG(t)
	defer cleanup()
	ownedTable(t, appDB)
	holdWidgetsLock(t, superDB)

	started := time.Now()
	result := NewIntrospector().WithLockPolicy(quickPolicy).ExecuteQuery(context.Background(), appDB, addColumn)

	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("DDL hung behind a lock for %s", elapsed)
	}
	for _, want := range []string{"busy", "lock timeout"} {
		if !strings.Contains(result.Error, want) {
			t.Errorf("error %q does not say %q", result.Error, want)
		}
	}
	if result.Guide != PostgresSchemaChangeGuide {
		t.Errorf("guide: got %q", result.Guide)
	}
}

func TestIntegration_ExecuteQuery_RetrySucceedsOnceTheLockIsReleased(t *testing.T) {
	superDB, appDB, cleanup := setupPG(t)
	defer cleanup()
	ownedTable(t, appDB)
	release := holdWidgetsLock(t, superDB)
	time.AfterFunc(500*time.Millisecond, release)

	policy := LockPolicy{Timeout: 200 * time.Millisecond, Retries: 10, Backoff: 100 * time.Millisecond}
	result := NewIntrospector().WithLockPolicy(policy).ExecuteQuery(context.Background(), appDB, addColumn)

	if result.Error != "" {
		t.Fatalf("a lock released within the retries still failed: %s", result.Error)
	}
	if !hasColumn(t, appDB, "nickname") {
		t.Fatal("the retried statement did not apply")
	}
}

func TestIntegration_ExecuteQuery_TheUsersOwnLockTimeoutIsRespected(t *testing.T) {
	superDB, appDB, cleanup := setupPG(t)
	defer cleanup()
	ownedTable(t, appDB)
	holdWidgetsLock(t, superDB)

	started := time.Now()
	result := NewIntrospector().WithLockPolicy(quickPolicy).
		ExecuteQuery(context.Background(), appDB, "SET LOCAL lock_timeout = '1500ms'; "+addColumn)

	elapsed := time.Since(started)
	if elapsed < 1400*time.Millisecond {
		t.Errorf("gave up after %s: the policy's 300ms overrode the user's 1500ms", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Errorf("took %s: a statement that sets its own timeout must not be retried", elapsed)
	}
	if !strings.Contains(result.Error, "lock timeout") || strings.Contains(result.Error, "busy") {
		t.Errorf("the user's own failure keeps its message: %q", result.Error)
	}
}

func TestIntegration_ExecuteQuery_WithoutALockTheStatementRunsOnce(t *testing.T) {
	_, appDB, cleanup := setupPG(t)
	defer cleanup()
	ownedTable(t, appDB)

	result := NewIntrospector().WithLockPolicy(quickPolicy).ExecuteQuery(context.Background(), appDB, addColumn)
	if result.Error != "" || result.Guide != "" {
		t.Fatalf("got %+v", result)
	}
}
