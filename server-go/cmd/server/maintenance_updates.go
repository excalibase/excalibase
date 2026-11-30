package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// maintenanceUpdateLockID is the advisory lock the maintenance updater leads
// on; distinct from every other lock id the platform takes.
const maintenanceUpdateLockID int64 = 0x6168_0acb_6d75_0751

// maintenanceUpdateInterval is how often the leader looks for databases whose
// maintenance window is open.
const maintenanceUpdateInterval = 5 * time.Minute

// maintenanceUpdatesWanted: the flag is on and this install can run it.
func maintenanceUpdatesWanted(cfg config.AppConfig) bool {
	return cfg.Features().Enabled(context.Background(), features.MaintenanceUpdates)
}

// startMaintenanceUpdates runs EXC-751: opted-in Postgres databases on
// Kubernetes are rolled onto the catalogue's newest image of their own major
// in their weekly window. Off unless FEATURE_MAINTENANCEUPDATES is on; a
// single host never runs it (the flag is unavailable there). Returns the stop.
func startMaintenanceUpdates(cfg config.AppConfig, sqlStore storage.PlatformStore, instances storage.InstanceStore,
	provSvc *service.ProvisioningService, kube k8s.KubeClient, sender email.Sender) func() {
	noop := func() { /* nothing was started */ }
	if !maintenanceUpdatesWanted(cfg) {
		return noop
	}
	updates, hasUpdates := sqlStore.(storage.MaintenanceUpdateStore)
	upgrades, hasUpgrades := sqlStore.(storage.MajorUpgradeStore)
	if !hasUpdates || !hasUpgrades || kube == nil || provSvc == nil {
		log.Println("WARN: maintenance updates are on but the platform database or Kubernetes is not wired; not started")
		return noop
	}
	updater := service.NewMaintenanceUpdater(service.MaintenanceUpdaterConfig{
		Instances: instances,
		Updates:   updates,
		Patcher:   service.NewK8sMaintenancePatcher(service.K8sMaintenancePatcherConfig{Client: kube}),
		Notifier: service.NewMaintenanceEmail(service.MaintenanceEmailConfig{
			Users: sqlStore, Sender: sender, ProductName: cfg.EmailProductName, DashboardURL: studioURL(cfg),
		}),
		Leader:  service.NewLeadership(leaderLock(sqlStore, maintenanceUpdateLockID)),
		Hold:    provSvc.HoldForMaintenanceUpdate,
		Allowed: provSvc.CheckMaintenanceAllowed,
		Busy:    service.MaintenanceBusyOnMajorUpgrade(upgrades),
	})
	log.Printf("Maintenance updates started (every %s; leader only)", maintenanceUpdateInterval)
	return updater.Start(context.Background(), maintenanceUpdateInterval)
}
