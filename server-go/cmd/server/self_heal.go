package main

import (
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// newRetryEscalator alerts the platform admins, through the alert path the
// backup-credential alert uses, once a retry has failed too often (EXC-873).
func newRetryEscalator(cfg config.AppConfig, alerts *service.AlertingService, notifier service.AlertNotifier) *service.RetryEscalator {
	return service.NewRetryEscalator(alerts, notifier, cfg.SelfHealAlertAfter)
}

// wireRetryEscalator hands what keeps failing to the platform admins (EXC-873), a function runtime that does
// not finish rolling out among it (EXC-1290). Called before anything can call a function.
func wireRetryEscalator(cfg config.AppConfig, sqlStore storage.PlatformStore, deps *handlerDeps,
	provSvc *service.ProvisioningService, fnHandler *handler.FunctionHandler) *service.RetryEscalator {
	escalator := newRetryEscalator(cfg, deps.alerts, adminAlertNotifier(cfg, sqlStore, deps.emailSender, deps.alerts))
	provSvc.SetRetryEscalator(escalator)
	fnHandler.SetRolloutAlerter(escalator)
	if sqlStore != nil {
		console := pgstore.NewAdminConsole(sqlStore.DB())
		escalator.SetOrgDeletesOpen(console.OrgDeletesOpen, console.OrgDeletesOrdered)
	}
	return escalator
}
