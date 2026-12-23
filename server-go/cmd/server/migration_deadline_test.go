package main

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// A request waits for its migration for service.MigrationSyncWait and then answers 202, so the request deadline
// must outlast that wait, or the request ends first and the customer never sees the answer.
func TestRequestDeadlineOutlastsTheWaitForAMigration(t *testing.T) {
	if requestDeadline <= service.MigrationSyncWait {
		t.Fatalf("request deadline %s, wait for a migration %s", requestDeadline, service.MigrationSyncWait)
	}
}

// The setting's default and the service's own are one number, and the read bound of a tenant connection outlasts it.
func TestMigrationBackgroundTimeoutAgreesAcrossPackages(t *testing.T) {
	if got := config.Load().MigrationBackgroundTimeout; got != service.MigrationBackgroundTimeout {
		t.Fatalf("config default %s, service default %s", got, service.MigrationBackgroundTimeout)
	}
	if projectdb.MigrationIOTimeout <= service.MigrationBackgroundTimeout+30*time.Second {
		t.Fatalf("read bound %s must outlast the run's limit %s", projectdb.MigrationIOTimeout, service.MigrationBackgroundTimeout)
	}
}
