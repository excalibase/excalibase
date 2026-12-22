package service

import (
	"testing"
	"time"
)

// A normal schema change on a big table takes minutes; the SQL editor and the
// API keep their short limits.
func TestMigrationStatementTimeoutIsFiveMinutes(t *testing.T) {
	if MigrationStatementTimeout != 5*time.Minute {
		t.Fatalf("got %s", MigrationStatementTimeout)
	}
	svc := NewMigrationService(nil, nil, nil)
	if svc.statementTimeout != MigrationStatementTimeout {
		t.Fatalf("a new service runs migrations under %s", svc.statementTimeout)
	}
}
