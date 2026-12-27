package main

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

const fillingCopiesMetric = "platform.mysql_copies_filling"

// watchFillingCopies alerts staff while a MySQL database's new copies have not filled in time (EXC-1012).
func watchFillingCopies(provSvc *service.ProvisioningService, alerts *service.AlertingService, notifier service.AlertNotifier) {
	provSvc.OnCopiesOverdue(fillingCopiesAlerts(alerts, notifier))
}

// fillingCopiesAlerts keeps one platform alert open while any database is overdue.
func fillingCopiesAlerts(alerts *service.AlertingService, notifier service.AlertNotifier) func([]string) {
	return func(overdue []string) {
		change := alerts.Track("", fillingCopiesMetric, len(overdue) > 0, func() domain.Alert {
			return domain.Alert{
				ID: fmt.Sprintf("%s-%d", fillingCopiesMetric, time.Now().UnixNano()), Severity: severityCritical,
				Message: "A MySQL database has waited over two hours for its new copies and its writes do not wait for them. The server log names it",
			}
		})
		if notifier != nil && (change.Raised != nil || change.Resolved != nil) {
			// The copies tick must not wait for mail.
			go notifier.Notify(context.Background(), change)
		}
	}
}
