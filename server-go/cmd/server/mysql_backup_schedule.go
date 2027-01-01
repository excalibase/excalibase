package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// mysqlBackupScheduleSweepInterval is how often MySQL projects are checked for
// the plan's backup schedule (EXC-1084). A project made on an older schedule
// is moved on the first pass; later passes only read.
const mysqlBackupScheduleSweepInterval = 10 * time.Minute

// mysqlBackupScheduleLockID leads the sweep across replicas.
const mysqlBackupScheduleLockID int64 = 0x6168_0acb_1084_5c0d

// startMySQLBackupScheduleSweep starts the sweep where MOCO serves MySQL and
// reports whether it did.
func startMySQLBackupScheduleSweep(lock storage.LeaderLock, mysql *provisioner.MySQLProvisioner, store storage.InstanceStore, claimer service.ProjectOperationClaimer) bool {
	if mysql == nil {
		return false
	}
	go service.NewMySQLBackupScheduleSweep(mysql, store, service.NewLeadership(lock), claimer).Run(context.Background(), mysqlBackupScheduleSweepInterval)
	log.Printf("MySQL backups: projects move to the daily schedule (checked every %s)", mysqlBackupScheduleSweepInterval)
	return true
}

// mysqlStatementBudgetSweepInterval bounds how long a restarted database keeps a server-wide limit.
const mysqlStatementBudgetSweepInterval = time.Minute

// mysqlStatementBudgetLockID leads the sweep across replicas.
const mysqlStatementBudgetLockID int64 = 0x6168_0acb_1260_5b0d

func startMySQLStatementBudgetSweep(lock storage.LeaderLock, mode domain.DeploymentMode, healer service.StatementBudgetHealer,
	store storage.InstanceStore) {
	sweep := service.NewMySQLStatementBudgetSweep(map[domain.DeploymentMode]service.StatementBudgetHealer{mode: healer},
		store, service.NewLeadership(lock))
	go sweep.Run(context.Background(), mysqlStatementBudgetSweepInterval)
}

// startMySQLBackupSweeps starts the sweeps that tend MOCO's backups of every
// MySQL project: the egress wait of their runs, their daily schedule and the statement limit, which the
// single host has too.
func startMySQLBackupSweeps(sqlStore storage.PlatformStore, mysql *provisioner.MySQLProvisioner,
	host *provisioner.DockerMySQLProvisioner, store storage.InstanceStore, claimer service.ProjectOperationClaimer) {
	startMySQLBackupWaitSweep(leaderLock(sqlStore, mysqlBackupWaitLockID), mysql, store)
	startMySQLBackupScheduleSweep(leaderLock(sqlStore, mysqlBackupScheduleLockID), mysql, store, claimer)
	if mysql != nil {
		startMySQLStatementBudgetSweep(leaderLock(sqlStore, mysqlStatementBudgetLockID), domain.ModeK8s, mysql, store)
	}
	if host != nil {
		startMySQLStatementBudgetSweep(leaderLock(sqlStore, mysqlStatementBudgetLockID), domain.ModeDocker, host, store)
	}
}
