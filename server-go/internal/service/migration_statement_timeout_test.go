package service

import (
	"testing"
	"time"
)

// A normal schema change on a big table takes minutes; the SQL editor and the
// API keep their short limits.
func TestMigrationStatementTimeoutIsNinetySeconds(t *testing.T) {
	if MigrationStatementTimeout != 90*time.Second {
		t.Fatalf("got %s", MigrationStatementTimeout)
	}
	svc := NewMigrationService(nil, nil, nil)
	if svc.statementTimeout != MigrationStatementTimeout {
		t.Fatalf("a new service runs migrations under %s", svc.statementTimeout)
	}
}
