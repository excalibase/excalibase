package service

import (
	"testing"
	"time"
)

// A normal schema change on a big table takes minutes: a migration runs in the background for up to 15 minutes on
// every plan, and a request waits only 20 seconds for it. The SQL editor and the API keep their short limits.
func TestMigrationBackgroundTimeoutIsFifteenMinutes(t *testing.T) {
	if MigrationBackgroundTimeout != 15*time.Minute || MigrationSyncWait != 20*time.Second {
		t.Fatalf("limit %s, wait %s", MigrationBackgroundTimeout, MigrationSyncWait)
	}
	svc := NewMigrationService(nil, nil, nil)
	if svc.statementTimeout != MigrationBackgroundTimeout || svc.syncWait != MigrationSyncWait {
		t.Fatalf("a new service runs migrations under %s and waits %s", svc.statementTimeout, svc.syncWait)
	}
	if got := svc.WithBackgroundTimeout(time.Hour).statementTimeout; got != time.Hour {
		t.Fatalf("the operator's limit was ignored: %s", got)
	}
	if got := svc.WithBackgroundTimeout(0).statementTimeout; got != time.Hour {
		t.Fatalf("a zero limit replaced the setting: %s", got)
	}
}
