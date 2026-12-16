package main

import (
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// newRetryEscalator alerts the platform admins, through the alert path the
// backup-credential alert uses, once a retry has failed too often (EXC-873).
func newRetryEscalator(cfg config.AppConfig, alerts *service.AlertingService, notifier service.AlertNotifier) *service.RetryEscalator {
	return service.NewRetryEscalator(alerts, notifier, cfg.SelfHealAlertAfter)
}
