//go:build integration

package schema

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

var mysqlQuickPolicy = LockPolicy{Timeout: time.Second, Retries: 1, Backoff: 20 * time.Millisecond}

const mysqlAddColumn = "ALTER TABLE kv ADD COLUMN note text"

// holdKVLock opens a transaction that has read kv, so an ALTER of it waits
// for the metadata lock.
func holdKVLock(t *testing.T, db *sql.DB) (release func()) {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "START TRANSACTION"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "SELECT * FROM kv"); err != nil {
		t.Fatal(err)
	}
	released := false
	release = func() {
		if !released {
			released = true
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			_ = conn.Close()
		}
	}
	t.Cleanup(release)
	return release
}

func mysqlKV(t *testing.T) (single, script *sql.DB) {
	t.Helper()
	single, script = mysqlProject(t)
	if seeded := NewMySQLCatalog().ExecuteQuery(context.Background(), script, "CREATE TABLE kv (k int PRIMARY KEY, v int)"); seeded.Error != "" {
		t.Fatal(seeded.Error)
	}
	return single, script
}

func TestIntegration_MySQL_DDLBehindALockFailsFast(t *testing.T) {
	t.Parallel()
	single, script := mysqlKV(t)
	holdKVLock(t, single)

	started := time.Now()
	result := NewMySQLCatalog().WithLockPolicy(mysqlQuickPolicy).ExecuteQuery(context.Background(), script, mysqlAddColumn)

	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("DDL hung behind a lock for %s", elapsed)
	}
	for _, want := range []string{"busy", "lock timeout"} {
		if !strings.Contains(result.Error, want) {
			t.Errorf("error %q does not say %q", result.Error, want)
		}
	}
	if result.Guide != MySQLSchemaChangeGuide {
		t.Errorf("guide: got %q", result.Guide)
	}
}

func TestIntegration_MySQL_RetrySucceedsOnceTheLockIsReleased(t *testing.T) {
	t.Parallel()
	single, script := mysqlKV(t)
	release := holdKVLock(t, single)
	time.AfterFunc(1500*time.Millisecond, release)

	policy := LockPolicy{Timeout: time.Second, Retries: 5, Backoff: 100 * time.Millisecond}
	result := NewMySQLCatalog().WithLockPolicy(policy).ExecuteQuery(context.Background(), script, mysqlAddColumn)

	if result.Error != "" {
		t.Fatalf("a lock released within the retries still failed: %s", result.Error)
	}
}

func TestIntegration_MySQL_TheUsersOwnLockWaitTimeoutIsRespected(t *testing.T) {
	t.Parallel()
	single, script := mysqlKV(t)
	holdKVLock(t, single)

	started := time.Now()
	result := NewMySQLCatalog().WithLockPolicy(LockPolicy{Timeout: time.Second, Retries: 3, Backoff: 20 * time.Millisecond}).
		ExecuteQuery(context.Background(), script, "SET SESSION lock_wait_timeout = 3; "+mysqlAddColumn)

	elapsed := time.Since(started)
	if elapsed < 2800*time.Millisecond || elapsed > 6*time.Second {
		t.Errorf("took %s, want about the user's 3s with no retry", elapsed)
	}
	if result.Error == "" || strings.Contains(result.Error, "busy") {
		t.Errorf("the user's own failure keeps its message: %q", result.Error)
	}
}

func TestIntegration_MySQL_ARetryDoesNotRerunAScript(t *testing.T) {
	t.Parallel()
	single, script := mysqlKV(t)
	holdKVLock(t, single)

	result := NewMySQLCatalog().WithLockPolicy(mysqlQuickPolicy).
		ExecuteQuery(context.Background(), script, "CREATE TABLE once (a int); "+mysqlAddColumn)

	if result.Error == "" {
		t.Fatal("expected the lock timeout")
	}
	again := NewMySQLCatalog().ExecuteQuery(context.Background(), script, "CREATE TABLE once (a int)")
	if !strings.Contains(again.Error, "already exists") {
		t.Fatalf("the first statement ran once and stayed applied: %q", again.Error)
	}
}

// A procedure that commits part of its work and then times out on a lock must
// not be run again: its committed insert would repeat.
func TestIntegration_MySQL_ACallThatCommitsPartIsNotRetried(t *testing.T) {
	t.Parallel()
	single, script := mysqlKV(t)
	for _, statement := range []string{
		"CREATE TABLE audit_log (n int)",
		"CREATE PROCEDURE migrate() BEGIN INSERT INTO audit_log VALUES (1); COMMIT; ALTER TABLE kv ADD COLUMN note text; END",
	} {
		if _, err := script.ExecContext(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	holdKVLock(t, single)

	policy := LockPolicy{Timeout: time.Second, Retries: 2, Backoff: 20 * time.Millisecond}
	result := NewMySQLCatalog().WithLockPolicy(policy).ExecuteQuery(context.Background(), script, "CALL migrate()")

	if result.Error == "" {
		t.Fatal("expected the lock timeout to fail the call")
	}
	var rows int
	if err := single.QueryRow("SELECT count(*) FROM audit_log").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("the committed insert ran %d times, want 1", rows)
	}
}

const mysqlUpdateRow = "UPDATE kv SET v = 2 WHERE k = 1"

// holdKVRow keeps row k=1 locked, as a long transaction of live traffic
// would. A DML waits on it for innodb_lock_wait_timeout, 50s by default.
func holdKVRow(t *testing.T, single, script *sql.DB) (release func()) {
	t.Helper()
	if seeded := NewMySQLCatalog().ExecuteQuery(context.Background(), script, "INSERT INTO kv VALUES (1, 1)"); seeded.Error != "" {
		t.Fatal(seeded.Error)
	}
	conn, err := single.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "START TRANSACTION"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "SELECT * FROM kv WHERE k = 1 FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	released := false
	release = func() {
		if !released {
			released = true
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			_ = conn.Close()
		}
	}
	t.Cleanup(release)
	return release
}

func TestIntegration_MySQL_RowLockedDMLFailsFast(t *testing.T) {
	t.Parallel()
	single, script := mysqlKV(t)
	holdKVRow(t, single, script)

	started := time.Now()
	result := NewMySQLCatalog().WithLockPolicy(mysqlQuickPolicy).ExecuteQuery(context.Background(), script, mysqlUpdateRow)

	// Two tries of the policy's 1s, not of the pool's own 5s row-lock wait.
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatalf("an UPDATE waited %s on a row lock", elapsed)
	}
	if !strings.Contains(result.Error, "busy") || result.Guide != MySQLSchemaChangeGuide {
		t.Errorf("got %+v", result)
	}
}

func TestIntegration_MySQL_RowLockedDMLRetrySucceedsOnceReleased(t *testing.T) {
	t.Parallel()
	single, script := mysqlKV(t)
	release := holdKVRow(t, single, script)
	time.AfterFunc(1500*time.Millisecond, release)

	policy := LockPolicy{Timeout: time.Second, Retries: 5, Backoff: 100 * time.Millisecond}
	result := NewMySQLCatalog().WithLockPolicy(policy).ExecuteQuery(context.Background(), script, mysqlUpdateRow)
	if result.Error != "" || result.AffectedRows != 1 {
		t.Fatalf("a row lock released within the retries still failed: %+v", result)
	}
}
