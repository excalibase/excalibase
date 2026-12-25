//go:build integration

package schema

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var nicknameColumn = AddColumnRequest{Name: "nickname", Type: "text", Nullable: true}

// assertBusy checks a structured route stopped by a lock says so, links the
// guide, and gave up in bounded time.
func assertBusy(t *testing.T, err error, guide string, started time.Time) {
	t.Helper()
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("the change hung behind a lock for %s", elapsed)
	}
	var busy *LockBusyError
	if !errors.As(err, &busy) {
		t.Fatalf("got %v, want the table-is-busy error", err)
	}
	if !strings.Contains(busy.Message, "busy") || busy.Guide != guide || !strings.Contains(err.Error(), guide) {
		t.Errorf("got %+v (%q)", busy, err.Error())
	}
}

func TestIntegration_StructuredRoutesBehindALockSayBusy(t *testing.T) {
	t.Parallel()
	superDB, appDB, cleanup := setupPG(t)
	defer cleanup()
	ownedTable(t, appDB)
	holdWidgetsLock(t, superDB)
	catalog := NewIntrospector().WithLockPolicy(quickPolicy)
	ctx := context.Background()
	renamed := "ident"

	routes := map[string]func() error{
		"add column": func() error {
			return catalog.AddColumn(ctx, appDB, "public", "widgets", nicknameColumn)
		},
		"alter column": func() error {
			return catalog.AlterColumn(ctx, appDB, "public", "widgets", "id", AlterColumnRequest{NewName: &renamed})
		},
		"create index": func() error {
			return catalog.CreateIndex(ctx, appDB, CreateIndexRequest{Name: "w_idx", Table: "widgets", Columns: []string{"id"}})
		},
		"drop table": func() error { return catalog.DropTable(ctx, appDB, "public", "widgets", false) },
	}
	for name, route := range routes {
		t.Run(name, func(t *testing.T) {
			started := time.Now()
			assertBusy(t, route(), PostgresSchemaChangeGuide, started)
		})
	}
	if hasColumn(t, superDB, nicknameColumn.Name) {
		t.Error("a change stopped by the lock was applied")
	}
}

func TestIntegration_StructuredRouteRetrySucceedsOnceTheLockIsReleased(t *testing.T) {
	t.Parallel()
	superDB, appDB, cleanup := setupPG(t)
	defer cleanup()
	ownedTable(t, appDB)
	release := holdWidgetsLock(t, superDB)
	time.AfterFunc(500*time.Millisecond, release)

	policy := LockPolicy{Timeout: 200 * time.Millisecond, Retries: 10, Backoff: 100 * time.Millisecond}
	err := NewIntrospector().WithLockPolicy(policy).
		AddColumn(context.Background(), appDB, "public", "widgets", nicknameColumn)
	if err != nil || !hasColumn(t, appDB, nicknameColumn.Name) {
		t.Fatalf("a lock released within the retries still failed: %v", err)
	}
}

// The route's lock timeout must not stay on a pooled connection for the next caller.
func TestIntegration_StructuredRouteLeavesNoLockTimeoutOnTheConnection(t *testing.T) {
	t.Parallel()
	_, appDB, cleanup := setupPG(t)
	defer cleanup()
	appDB.SetMaxOpenConns(1)
	ownedTable(t, appDB)

	if err := NewIntrospector().WithLockPolicy(quickPolicy).
		AddColumn(context.Background(), appDB, "public", "widgets", nicknameColumn); err != nil {
		t.Fatal(err)
	}
	var setting string
	if err := appDB.QueryRow("SHOW lock_timeout").Scan(&setting); err != nil {
		t.Fatal(err)
	}
	if setting != "0" {
		t.Errorf("lock_timeout left at %q on the pooled connection", setting)
	}
}

func TestIntegration_MySQL_StructuredRouteBehindALockSaysBusy(t *testing.T) {
	t.Parallel()
	single, script := mysqlKV(t)
	holdKVLock(t, single)

	started := time.Now()
	err := NewMySQLCatalog().WithLockPolicy(mysqlQuickPolicy).
		AddColumn(context.Background(), script, "public", "kv", AddColumnRequest{Name: "note", Type: "text", Nullable: true})
	assertBusy(t, err, MySQLSchemaChangeGuide, started)
}
