package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// EXC-1198: a count that fails refuses every new database and disk, so staff hear of it, without the cause.
func TestAFailedStorageCountAlertsStaffAndClearsWhenItWorks(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	heard := storageCountAlerts(alerts, nil)
	heard(errors.New(`namespaces "x" is forbidden`))
	open := alerts.GetActiveAlerts()
	if len(open) != 1 || open[0].ProjectID != "" || open[0].Severity != "CRITICAL" || strings.Contains(open[0].Message, "forbidden") {
		t.Fatalf("open alerts %+v", open)
	}
	heard(nil)
	if open := alerts.GetActiveAlerts(); len(open) != 0 {
		t.Fatalf("still open %+v", open)
	}
}
