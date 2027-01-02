package main

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// containerParityLockID leads the parity check of project containers.
const containerParityLockID int64 = 0x6168_0acb_c0a1_7e01

// startContainerParity checks every few minutes, on the leading replica, that
// the previous release's writes and the projects table agree, and alerts when
// they do not (EXC-764 R1). It returns the stop, or nil when the store cannot
// read parity.
func startContainerParity(sqlStore storage.PlatformStore, alerts *service.AlertingService, notifier service.AlertNotifier, backups service.BackupStorageSource, files service.ProjectObjectPurger) func() {
	checker, ok := sqlStore.(service.ContainerParityChecker)
	if !ok || alerts == nil {
		return nil
	}
	job := service.NewContainerParityJob(checker, alerts, service.NewLeadership(leaderLock(sqlStore, containerParityLockID)))
	if sweeper, ok := sqlStore.(service.ContainerSweeper); ok {
		job.SetSweeper(sweeper)
		job.SetRemovalGate(removalGateOf(backups))
	}
	if purger := serviceBackupPurgerOf(sqlStore, backups, files); purger != nil {
		job.SetBackupPurger(purger)
	}
	if notifier != nil {
		job.SetNotifier(notifier)
	}
	log.Printf("container parity check started (every %s)", service.ContainerParityEvery)
	return job.Start(context.Background(), service.ContainerParityEvery)
}

// serviceBackupPurgerOf is the purge of a deleted container's kept service backups, or nil for a store that
// holds none or when the platform has no backup store to remove objects from. With files, a held database's stored
// files (EXC-944) are purged by the same pass that purges its held backup.
func serviceBackupPurgerOf(sqlStore storage.PlatformStore, backups service.BackupStorageSource, files service.ProjectObjectPurger) *service.ServiceBackupPurger {
	retained, ok := sqlStore.(storage.RetainedServiceBackupStore)
	if !ok || backups == nil {
		return nil
	}
	var remover service.ServiceBackupObjectRemover = service.NewBackupLocationRemover(backups, service.AWSObjectDeleterFactory(backupUsePathStyle()))
	// Without file storage a due files record is refused, so the row stays instead of going unpurged (EXC-944).
	remover = service.NewHeldFilesRemover(files, remover)
	purger := service.NewServiceBackupPurger(retained, remover)
	purger.Older = removalGateOf(backups)
	return purger
}
