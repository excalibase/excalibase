//go:build integration

package schema

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// serverLimit is the plan's statement_timeout as the cluster sets it: a default
// every new session starts with. Idle connections are dropped so the next one
// starts under it.
func serverLimit(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec("ALTER ROLE CURRENT_USER SET statement_timeout = '1s'"); err != nil {
		t.Fatal(err)
	}
	db.SetMaxIdleConns(0)
	db.SetMaxIdleConns(2)
}

// A server-wide statement_timeout (the plan's limit) is what cut a migration
// at 15 s on staging: the run's own limit replaces it for the run, and the
// connection goes back to the pool with the server's setting.
func TestIntegration_ExecPostgresWithin_OwnLimitReplacesTheServersAndIsTakenOffAgain(t *testing.T) {
	t.Parallel()
	_, appDB, cleanup := setupPG(t)
	defer cleanup()
	serverLimit(t, appDB)
	appDB.SetMaxOpenConns(1)

	if _, err := NewIntrospector().lockPolicy.ExecPostgres(context.Background(), appDB, "SELECT pg_sleep(2)"); err == nil {
		t.Fatal("control: the server's 1 s limit must cut a 2 s statement")
	}
	if _, err := NewIntrospector().lockPolicy.ExecPostgresWithin(context.Background(), appDB, "SELECT pg_sleep(2)", 10*time.Second); err != nil {
		t.Fatalf("a run under its own 10 s limit was cut: %v", err)
	}
	var setting string
	if err := appDB.QueryRow("SHOW statement_timeout").Scan(&setting); err != nil || setting != "1s" {
		t.Fatalf("the pooled connection kept the run's limit: %q, %v", setting, err)
	}
}

func TestIntegration_ExecPostgresWithin_ACutStatementNamesTheLimit(t *testing.T) {
	t.Parallel()
	_, appDB, cleanup := setupPG(t)
	defer cleanup()
	_, err := NewIntrospector().lockPolicy.ExecPostgresWithin(context.Background(), appDB, "SELECT pg_sleep(3)", time.Second)
	if err == nil || !strings.Contains(err.Error(), "ran longer than 1 second and was stopped") || strings.Contains(err.Error(), "pq:") {
		t.Fatalf("err = %v", err)
	}
}

// Studio's /ddl keeps the server's limit; when it cuts, the answer names
// that limit read back from the connection.
func TestIntegration_ExecuteDDL_ACutNamesTheServersLimitNotTheDriverText(t *testing.T) {
	t.Parallel()
	_, appDB, cleanup := setupPG(t)
	defer cleanup()
	serverLimit(t, appDB)
	result := NewIntrospector().ExecuteDDL(context.Background(), appDB, "SELECT pg_sleep(3)")
	if result.Success || !strings.Contains(result.Error, "ran longer than 1 second and was stopped") || strings.Contains(result.Error, "pq:") || !result.ServerRefused {
		t.Fatalf("%+v", result)
	}
}

func TestIntegration_ExecuteQuery_ACutNamesTheEditorsLimit(t *testing.T) {
	t.Parallel()
	_, appDB, cleanup := setupPG(t)
	defer cleanup()
	result := NewIntrospector().WithStatementTimeout(time.Second).ExecuteQuery(context.Background(), appDB, "SELECT pg_sleep(3)")
	if !strings.Contains(result.Error, "ran longer than 1 second and was stopped") || strings.Contains(result.Error, "pq:") || !result.ServerRefused {
		t.Fatalf("%+v", result)
	}
}

func TestIntegration_ExecuteReadOnlyQuery_ACutNamesTheLimit(t *testing.T) {
	t.Parallel()
	_, appDB, cleanup := setupPG(t)
	defer cleanup()
	result := NewIntrospector().WithStatementTimeout(time.Second).ExecuteReadOnlyQuery(context.Background(), appDB, "SELECT pg_sleep(3)")
	if !strings.Contains(result.Error, "ran longer than 1 second and was stopped") || strings.Contains(result.Error, "pq:") {
		t.Fatalf("%+v", result)
	}
}
