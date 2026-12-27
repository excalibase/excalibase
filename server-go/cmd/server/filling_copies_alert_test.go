package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

func TestCopiesThatDoNotFillRaiseOnePlatformAlertUntilTheyDo(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	report := fillingCopiesAlerts(alerts, nil)
	open := func() int { return len(alerts.GetActiveAlertsForProject("")) }
	report(nil)
	if open() != 0 {
		t.Fatalf("%d alerts with nothing overdue", open())
	}
	report([]string{"p1"})
	report([]string{"p1", "p2"})
	if open() != 1 {
		t.Fatalf("%d alerts, want one", open())
	}
	report(nil)
	if open() != 0 {
		t.Errorf("%d alerts after the copies filled", open())
	}
}
