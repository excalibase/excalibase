package main

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// backupRecordSyncLockID elects the one replica that copies the operator's backups into backup_records.
const backupRecordSyncLockID int64 = 0x6261_636b_7379_0898

// startBackupRecordSync fills backup_records for Kubernetes Postgres projects,
// whose backups the operator holds (EXC-898), and reports whether it started.
// Single-host adapters write their own records.
func startBackupRecordSync(cfg config.AppConfig, lock storage.LeaderLock, records service.BackupRecordWriter, store storage.InstanceStore, backups *service.BackupService) bool {
	adapter := backups.K8sPostgres()
	if adapter == nil || cfg.ProvisionerMode == "docker" || cfg.BackupRecordSyncInterval <= 0 {
		return false
	}
	sync := service.NewBackupRecordSync(store, adapter, records, cfg.BackupRecordSyncLookback)
	sync.StartLoop(context.Background(), service.NewLeadership(lock), cfg.BackupRecordSyncInterval)
	log.Printf("backup records: Kubernetes backups are copied every %s", cfg.BackupRecordSyncInterval)
	return true
}
