package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const diskGuardLockID int64 = 0x6469_736b_6775_1046

// withDiskGuard starts the disk guard beside the metrics loop, and stops both together.
func withDiskGuard(stopMetrics func(), cfg config.AppConfig, sqlStore storage.PlatformStore, kube k8s.KubeClient,
	provisioning *service.ProvisioningService, alerts *service.AlertingService, mail email.Sender) (stop func()) {
	stopGuard := startDiskGuard(cfg, sqlStore, kube, provisioning, alerts, mail)
	return func() {
		stopGuard()
		stopMetrics()
	}
}

// startDiskGuard holds a database read-only before its disk is full (EXC-1046). It needs CloudNativePG:
// a single host's databases share the machine's disk. The returned stop ends it.
func startDiskGuard(cfg config.AppConfig, sqlStore storage.PlatformStore, kube k8s.KubeClient, provisioning *service.ProvisioningService,
	alerts *service.AlertingService, mail email.Sender) (stop func()) {
	if kube == nil || provisioning == nil || cfg.ProvisionerMode == singleHostMode {
		return func() {
			// no guard was started, so there is nothing to stop
		}
	}
	guard := newDiskGuard(cfg, sqlStore, provisioning, alerts, mail)
	return guard.Start(context.Background(), service.NewLeadership(leaderLock(sqlStore, diskGuardLockID)))
}

// newDiskGuard is the guard as the operator configured it.
func newDiskGuard(cfg config.AppConfig, sqlStore storage.PlatformStore, provisioning *service.ProvisioningService,
	alerts *service.AlertingService, mail email.Sender) *service.DiskGuard {
	// The metrics loop mails what the guard raises.
	guard := service.NewDiskGuard(provisioning, alerts, customerDiskNotices(cfg, sqlStore, alerts, mail))
	if notifier := adminAlertNotifier(cfg, sqlStore, mail, alerts); notifier != nil {
		guard.SetNotifier(notifier)
	}
	if !config.DiskGuardEnabled() {
		guard.SwitchOff()
	}
	return guard
}
