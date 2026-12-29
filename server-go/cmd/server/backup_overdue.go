package main

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// backupOverdueLockID elects the one replica that looks for databases without a finished backup.
const backupOverdueLockID int64 = 0x6261_636b_6475_1335

// backupOverdueInterval is how often: the line is a day, and each look lists a database's backups.
const backupOverdueInterval = 15 * time.Minute

type overdueCheckDeps struct {
	sqlStore  storage.PlatformStore
	lock      storage.LeaderLock
	kube      k8s.KubeClient
	instances storage.InstanceStore
	backups   *service.BackupService
	alerts    *service.AlertingService
	notifier  service.AlertNotifier
}

// wireBackupWatch wires the scheduler and then the check that backups really finish; it returns the
// check's stop.
func wireBackupWatch(cfg config.AppConfig, sqlStore storage.PlatformStore, kube k8s.KubeClient, instances storage.InstanceStore,
	deps *handlerDeps, provSvc *service.ProvisioningService, scheduler *service.BackupScheduler) (stop func()) {
	wireBackupScheduler(deps.backupHandler, provSvc, scheduler)
	if deps.backupHandler == nil {
		return func() {
			// no backups, so there is nothing to watch
		}
	}
	stopCheck := startBackupOverdueCheck(overdueCheckDeps{sqlStore: sqlStore, lock: leaderLock(sqlStore, backupOverdueLockID),
		kube: kube, instances: instances, backups: deps.backupHandler.Service(), alerts: deps.alerts,
		notifier: adminAlertNotifier(cfg, sqlStore, deps.emailSender, deps.alerts)})
	if stopCheck == nil {
		return func() {
			// no alert table, so nothing was started
		}
	}
	return stopCheck
}

// startBackupOverdueCheck gives the backup list and the platform's alerts one rule for a database with
// no finished backup (EXC-1335), and returns the check's stop; nil when there is nowhere to raise it.
func startBackupOverdueCheck(deps overdueCheckDeps) (stop func()) {
	var runs service.ClusterRunsSince
	if deps.kube != nil {
		runs = service.ClusterRuns(deps.kube)
	}
	var schedules service.ScheduleOf
	if deps.sqlStore != nil {
		if table := deps.sqlStore.BackupSchedules(); table != nil {
			schedules = table.GetSchedule
		}
	}
	deps.backups.SetStandingSources(runs, schedules, nil)
	if deps.alerts == nil {
		return nil
	}
	monitor := service.NewBackupOverdueMonitor(deps.instances, deps.backups, deps.alerts, time.Now)
	if deps.notifier != nil {
		monitor.SetNotifier(deps.notifier)
	}
	return monitor.StartLoop(context.Background(), service.NewLeadership(deps.lock), backupOverdueInterval)
}
