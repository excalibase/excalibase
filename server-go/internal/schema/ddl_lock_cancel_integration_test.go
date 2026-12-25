//go:build integration

package schema

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func sessionSettings(t *testing.T, db *sql.DB) [3]string {
	t.Helper()
	var got [3]string
	err := db.QueryRow("SELECT current_setting('lock_timeout'), current_setting('standard_conforming_strings'), current_setting('statement_timeout')").Scan(&got[0], &got[1], &got[2])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// EXC-1297: an atomic run sets everything for its transaction, so however it ends the pooled session is as it was.
func TestIntegration_ExecPostgresAtomic_LeavesTheSessionAsItWas(t *testing.T) {
	_, appDB, cleanup := setupPG(t)
	defer cleanup()
	appDB.SetMaxOpenConns(1)
	before := sessionSettings(t, appDB)
	for _, tc := range []struct {
		name, script string
		cancelAfter  time.Duration
		fails        bool
	}{
		{"committed", `CREATE TABLE ran (note text DEFAULT 'a\b')`, 0, false},
		{"committed with settings of its own", "SET lock_timeout = '9s'; SET standard_conforming_strings = off", 0, false},
		{"failed with settings of its own", "SET lock_timeout = '9s'; SELECT 1/0", 0, true},
		{"cancelled", "SET lock_timeout = '9s'; SELECT pg_sleep(60)", 300 * time.Millisecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelAfter > 0 {
				time.AfterFunc(tc.cancelAfter, cancel)
			}

			_, err := quickPolicy.ExecPostgresAtomicWithin(ctx, appDB, tc.script, time.Minute)

			if (err != nil) != tc.fails {
				t.Fatalf("err = %v", err)
			}
			if after := sessionSettings(t, appDB); after != before {
				t.Errorf("session settings %q, were %q", after, before)
			}
		})
	}
}

// A versioned script may choose its isolation level, which Postgres allows only before the transaction's first query:
// what a run under a statement limit sets first must not count as one.
func TestIntegration_ExecPostgresAtomic_AScriptUnderALimitMaySetItsIsolationLevel(t *testing.T) {
	_, appDB, cleanup := setupPG(t)
	defer cleanup()
	const script = "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE; " +
		"CREATE TABLE chosen AS SELECT current_setting('transaction_isolation') AS level, current_setting('statement_timeout') AS cap"

	if _, err := quickPolicy.ExecPostgresAtomicWithin(context.Background(), appDB, script, time.Minute); err != nil {
		t.Fatal(err)
	}

	var level, limit string
	if err := appDB.QueryRow("SELECT level, cap FROM chosen").Scan(&level, &limit); err != nil {
		t.Fatal(err)
	}
	if level != "serializable" || limit != "1min" {
		t.Errorf("level %q, statement_timeout %q", level, limit)
	}
}
