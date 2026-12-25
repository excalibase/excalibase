//go:build integration

package schema

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"
)

// lockedRowTable is a table with row id=1 that another session holds locked,
// and an uncommitted insert of id=2, as live traffic in long transactions would.
func lockedRowTable(t *testing.T) (superDB, appDB *sql.DB, release func()) {
	t.Helper()
	superDB, appDB, cleanup := setupPG(t)
	t.Cleanup(cleanup)
	if _, err := appDB.Exec("CREATE TABLE gadgets (id int PRIMARY KEY, v int); INSERT INTO gadgets VALUES (1, 1)"); err != nil {
		t.Fatal(err)
	}
	tx, err := superDB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("SELECT * FROM gadgets WHERE id = 1 FOR UPDATE; INSERT INTO gadgets VALUES (2, 2)"); err != nil {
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
	return superDB, appDB, release
}

// boundedTestContext makes a write that waits on the lock without limit fail
// the test instead of hanging it.
func boundedTestContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestIntegration_RowWritesBehindALockSayBusy(t *testing.T) {
	t.Parallel()
	_, appDB, _ := lockedRowTable(t)
	catalog := NewIntrospector().WithLockPolicy(quickPolicy)
	ctx := boundedTestContext(t)

	writes := map[string]func() error{
		"insert": func() error {
			_, err := catalog.InsertRow(ctx, appDB, "public", "gadgets", map[string]interface{}{"id": json.Number("2")})
			return err
		},
		"update": func() error {
			return catalog.UpdateRow(ctx, appDB, "public", "gadgets", "id", "1", map[string]interface{}{"v": json.Number("9")})
		},
		"delete": func() error { return catalog.DeleteRow(ctx, appDB, "public", "gadgets", "id", "1") },
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			started := time.Now()
			assertBusy(t, write(), PostgresSchemaChangeGuide, started)
		})
	}
}

func TestIntegration_RowWriteRetrySucceedsOnceTheLockIsReleased(t *testing.T) {
	t.Parallel()
	_, appDB, release := lockedRowTable(t)
	appDB.SetMaxOpenConns(1)
	time.AfterFunc(500*time.Millisecond, release)

	policy := LockPolicy{Timeout: 200 * time.Millisecond, Retries: 10, Backoff: 100 * time.Millisecond}
	err := NewIntrospector().WithLockPolicy(policy).
		UpdateRow(context.Background(), appDB, "public", "gadgets", "id", "1", map[string]interface{}{"v": json.Number("9")})
	if err != nil {
		t.Fatalf("a lock released within the retries still failed: %v", err)
	}
	var setting string
	if err := appDB.QueryRow("SHOW lock_timeout").Scan(&setting); err != nil {
		t.Fatal(err)
	}
	if setting != "0" {
		t.Errorf("lock_timeout left at %q on the pooled connection", setting)
	}
}

func TestIntegration_MySQL_RowWritesBehindALockSayBusy(t *testing.T) {
	t.Parallel()
	single, script := mysqlKV(t)
	holdKVRow(t, single, script)
	catalog := NewMySQLCatalog().WithLockPolicy(mysqlQuickPolicy)
	ctx := boundedTestContext(t)

	writes := map[string]func() error{
		"insert": func() error {
			_, err := catalog.InsertRow(ctx, single, "public", "kv", map[string]interface{}{"k": json.Number("1"), "v": json.Number("1")})
			return err
		},
		"update": func() error {
			return catalog.UpdateRow(ctx, single, "public", "kv", "k", "1", map[string]interface{}{"v": json.Number("9")})
		},
		"delete": func() error { return catalog.DeleteRow(ctx, single, "public", "kv", "k", "1") },
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			started := time.Now()
			err := write()
			// Two tries of the policy's 1s, not of the pool's own 5s row-lock wait.
			if elapsed := time.Since(started); elapsed > 4*time.Second {
				t.Fatalf("waited %s on a row lock", elapsed)
			}
			assertBusy(t, err, MySQLSchemaChangeGuide, started)
		})
	}
}

func TestIntegration_MySQL_RowWriteRetrySucceedsOnceTheLockIsReleased(t *testing.T) {
	t.Parallel()
	single, script := mysqlKV(t)
	release := holdKVRow(t, single, script)
	time.AfterFunc(1500*time.Millisecond, release)

	policy := LockPolicy{Timeout: time.Second, Retries: 5, Backoff: 100 * time.Millisecond}
	err := NewMySQLCatalog().WithLockPolicy(policy).
		UpdateRow(context.Background(), single, "public", "kv", "k", "1", map[string]interface{}{"v": json.Number("9")})
	if err != nil {
		t.Fatalf("a row lock released within the retries still failed: %v", err)
	}
}
