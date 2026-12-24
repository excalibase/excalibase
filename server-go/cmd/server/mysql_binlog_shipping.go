package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// mysqlBinlogShipInterval is how often MySQL binlogs are shipped between
// backups (EXC-587); it bounds how far behind now a restore can reach.
const mysqlBinlogShipInterval = time.Minute

// mysqlBinlogShipLockID leads the Kubernetes ship sweep across replicas.
const mysqlBinlogShipLockID int64 = 0x6168_0acb_0587_b16e

// mysqlSweepTells is what the Kubernetes sweep reports to and holds with.
type mysqlSweepTells struct {
	alerts   *service.AlertingService
	notifier service.AlertNotifier
	holder   service.DiskHolder
}

// startMySQLBinlogShipping starts the ship sweep of each mode that serves
// MySQL, only with its feature on, and returns how many it started.
func startMySQLBinlogShipping(flags features.Flags, lock storage.LeaderLock, kube *service.MySQLBackupAdapter,
	host *service.HostMySQLBackupAdapter, store storage.InstanceStore, tells mysqlSweepTells) int {

	started := 0
	leader := service.NewLeadership(lock)
	if kube != nil {
		sweep := service.NewMySQLBinlogSweep(kube, store, leader)
		sweep.SetAlerts(tells.alerts, tells.notifier)
		sweep.SetHolder(tells.holder)
		go sweep.Run(context.Background(), mysqlBinlogShipInterval)
		started++
	}
	if host != nil {
		go service.NewHostMySQLBinlogSweep(host, store, leader).Run(context.Background(), mysqlBinlogShipInterval)
		started++
	}
	if started > 0 {
		log.Printf("MySQL binlogs: shipped every %s between backups", mysqlBinlogShipInterval)
	}
	return started
}
