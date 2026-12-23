package main

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

const (
	storageCountMetric = "platform.storage_count"
	severityCritical   = "CRITICAL"
)

// watchStorageCounts alerts staff on a count that fails, then starts the periodic one.
func watchStorageCounts(budget *storagebudget.Budget, alerts *service.AlertingService, notifier service.AlertNotifier) {
	budget.OnCount(storageCountAlerts(alerts, notifier))
	startStorageMetrics(context.Background(), budget)
}

// storageCountAlerts keeps one platform alert open while the storage budget cannot be counted (EXC-1198).
func storageCountAlerts(alerts *service.AlertingService, notifier service.AlertNotifier) func(error) {
	return func(failure error) {
		change := alerts.Track("", storageCountMetric, failure != nil, func() domain.Alert {
			return domain.Alert{
				ID: fmt.Sprintf("%s-%d", storageCountMetric, time.Now().UnixNano()), Severity: severityCritical,
				Message: "The platform's storage could not be counted, so creates and disk growth are refused. The cause is in the server log",
			}
		})
		if notifier != nil && (change.Raised != nil || change.Resolved != nil) {
			// The count runs while the budget is held: mail must not hold it.
			go notifier.Notify(context.Background(), change)
		}
	}
}
