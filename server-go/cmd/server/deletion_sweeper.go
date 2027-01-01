package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const deletionSweepLockID int64 = 0x6168_0acb_de1e_7e47

// startDeletionSweeper boots the sweep that hard-deletes projects whose grace
// period has ended, purges kept backups whose retention has ended and runs
// retention for engines that never delete their own backups. Cloud replicas
// elect a leader on their own advisory key so only one sweeps.
func startDeletionSweeper(cfg config.AppConfig, sqlStore storage.PlatformStore, work service.DeletionSweepWork,
	retention service.BackupRetentionWork, accounts service.AccountDeletionWork) func() {
	lock := leaderLock(sqlStore, deletionSweepLockID)
	every := deletionSweepEvery()
	sweeper := service.NewDeletionSweeper(service.DeletionSweeperConfig{Older: removalGateOf(work), Work: work, Retention: retention, Accounts: accounts, Lock: lock, Interval: every})
	sweeper.Start(context.Background())
	log.Printf("Deletion sweep started (every %s; projects hard-deleted %s after DELETE, kept backups purged %s after that)",
		every, service.DeletionGracePeriod, service.RetainedBackupPeriod)
	return sweeper.Stop
}

// deletionSweepEvery is the sweep's interval: the default, or the operator's shorter one.
func deletionSweepEvery() time.Duration {
	return config.DeletionSweepInterval(service.DefaultDeletionSweepInterval)
}
