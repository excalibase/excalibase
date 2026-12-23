package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// mysqlBackupWaitSweepInterval is how often MOCO's backup CronJobs are checked
// for their egress wait (EXC-586), and finished runs relieved of their work
// disks (EXC-1176), so a run's disk is held this long at most. Attaching, relinking and resuming add it at
// once; the sweep heals CronJobs made before the wait existed or remade by MOCO.
const mysqlBackupWaitSweepInterval = 5 * time.Minute

// mysqlBackupWaitLockID leads the sweep across replicas.
const mysqlBackupWaitLockID int64 = 0x6168_0acb_0586_ea17

// startMySQLBackupWaitSweep starts the sweep where MOCO serves MySQL and
// reports whether it did.
func startMySQLBackupWaitSweep(lock storage.LeaderLock, mysql *provisioner.MySQLProvisioner, store storage.InstanceStore) bool {
	if mysql == nil {
		return false
	}
	go service.NewMySQLBackupWaitSweep(mysql, store, service.NewLeadership(lock)).Run(context.Background(), mysqlBackupWaitSweepInterval)
	log.Printf("MySQL backups: runs wait for their egress and finished runs give back their disks (checked every %s)", mysqlBackupWaitSweepInterval)
	return true
}
