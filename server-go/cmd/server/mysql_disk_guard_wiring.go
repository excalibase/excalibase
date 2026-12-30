package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const mysqlDiskGuardLockID int64 = 0x6469_736b_6d79_1260

// startMySQLDiskGuard holds a MySQL database read-only before its disk is full (EXC-1260). Only
// MOCO's databases are watched: adapter is nil where there is no MOCO.
func startMySQLDiskGuard(cfg config.AppConfig, sqlStore storage.PlatformStore, adapter *service.MySQLBackupAdapter,
	provisioning *service.ProvisioningService, alerts *service.AlertingService, mail email.Sender) service.DiskHolder {
	if adapter == nil || provisioning == nil {
		return nil
	}
	guard := service.NewMySQLDiskGuard(provisioning, adapter, customerDiskNotices(cfg, sqlStore, alerts, mail))
	guard.SetAlerts(alerts, adminAlertNotifier(cfg, sqlStore, mail, alerts))
	if !config.DiskGuardEnabled() {
		guard.SwitchOff()
	}
	guard.Start(context.Background(), service.NewLeadership(leaderLock(sqlStore, mysqlDiskGuardLockID)))
	return guard
}

// mysqlLogCare is what the care of MySQL's logs is wired from.
type mysqlLogCare struct {
	adapter      *service.MySQLBackupAdapter
	host         *service.HostMySQLBackupAdapter
	store        storage.InstanceStore
	provisioning *service.ProvisioningService
	alerts       *service.AlertingService
	mail         email.Sender
}

// startMySQLLogCare starts what keeps MySQL's logs off a customer's disk: the sweep that uploads and
// removes them, and the guard of the disk. It runs after the alert service, which both tell staff through.
func startMySQLLogCare(cfg config.AppConfig, sqlStore storage.PlatformStore, care mysqlLogCare) {
	if care.adapter != nil && care.provisioning != nil {
		care.adapter.SetOperationClaimer(care.provisioning)
	}
	// The guard first: the sweep holds a nearly full database before it uploads anything.
	holder := startMySQLDiskGuard(cfg, sqlStore, care.adapter, care.provisioning, care.alerts, care.mail)
	startMySQLBinlogShipping(cfg.Features(), leaderLock(sqlStore, mysqlBinlogShipLockID), care.adapter, care.host, care.store,
		mysqlSweepTells{care.alerts, adminAlertNotifier(cfg, sqlStore, care.mail, care.alerts), holder})
}
