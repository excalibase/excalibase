package main

import (
	"context"
	"database/sql"
	"log"
	"os"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// poolAlertSweepLockID leads the resolving of pool alerts whose replica is gone.
const poolAlertSweepLockID int64 = 0x6168_0acb_9001_a1e7

// newPoolPressureMonitor builds the monitor with its place in a fleet: its own
// alert per replica, the admins mailed like every other platform alert, a
// heartbeat on a connection apart from the pool it watches, and the leader's
// sweep of the alerts of replicas that are gone. Nil without a pool to watch.
func newPoolPressureMonitor(cfg config.AppConfig, sqlStore storage.PlatformStore, alerts *service.AlertingService, mail email.Sender) *service.PoolPressureMonitor {
	pool, ok := sqlStore.(interface{ DB() *sql.DB })
	if !ok || pool.DB() == nil {
		return nil
	}
	monitor := service.NewPoolPressureMonitor(pool.DB().Stats, alerts, time.Now)
	replica, err := os.Hostname()
	if err != nil {
		log.Printf("WARN: pool pressure alert is not keyed per replica: %v", err)
	}
	monitor.SetReplica(replica)
	monitor.SetHeartbeats(pgstore.NewReplicaHeartbeats(heartbeatDB(sqlStore)))
	monitor.SetLeadership(service.NewLeadership(leaderLock(sqlStore, poolAlertSweepLockID)))
	if notifier := adminAlertNotifier(cfg, sqlStore, mail, alerts); notifier != nil {
		monitor.SetNotifier(notifier)
	}
	return monitor
}

// heartbeatDB is the connection heartbeats go through: the store's probe
// connection, so they keep flowing while the request pool is exhausted.
func heartbeatDB(sqlStore storage.PlatformStore) *sql.DB {
	if probing, ok := sqlStore.(interface{ ProbeDB() *sql.DB }); ok {
		return probing.ProbeDB()
	}
	return sqlStore.DB()
}

// startPoolPressureMonitor alerts when the platform database pool stays full
// (EXC-746).
func startPoolPressureMonitor(cfg config.AppConfig, sqlStore storage.PlatformStore, alerts *service.AlertingService, mail email.Sender, refuseRemoving func(context.Context) error) *service.PoolPressureMonitor {
	// The platform's other leader-only sweep that raises a platform alert shares this wiring (main.go is at its size
	// limit): the account email retention sweep (EXC-1111d), which runs for the life of the process.
	_ = wireEmailRetention(cfg, sqlStore, alerts, adminAlertNotifier(cfg, sqlStore, mail, alerts), refuseRemoving)
	monitor := newPoolPressureMonitor(cfg, sqlStore, alerts, mail)
	if monitor != nil {
		go monitor.Run(context.Background())
	}
	return monitor
}
