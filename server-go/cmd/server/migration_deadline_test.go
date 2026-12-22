package main

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// The request deadline must outlast a migration's statement limit, or the
// request ends first and the customer never sees the plain sentence.
func TestRequestDeadlineOutlastsAMigrationStatement(t *testing.T) {
	if requestDeadline <= service.MigrationStatementTimeout || requestDeadline > service.MigrationStatementTimeout+time.Minute {
		t.Fatalf("request deadline %s, migration limit %s", requestDeadline, service.MigrationStatementTimeout)
	}
}
