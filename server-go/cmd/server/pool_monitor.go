package main

import (
	"context"
	"database/sql"
	"log"
	"os"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// poolAlertSweepLockID leads the resolving of pool alerts whose replica is gone.
const poolAlertSweepLockID int64 = 0x6168_0acb_9001_a1e7

// startPoolPressureMonitor alerts when the platform database pool stays full
// (EXC-746). Each replica watches its own pool and keeps its own alert.
func startPoolPressureMonitor(sqlStore storage.PlatformStore, alerts *service.AlertingService) *service.PoolPressureMonitor {
	pool, ok := sqlStore.(interface{ DB() *sql.DB })
	if !ok || pool.DB() == nil {
		return nil
	}
	monitor := service.NewPoolPressureMonitor(pool.DB().Stats, alerts, time.Now)
	// Its own alert per replica: the pool is a per-process fact.
	replica, err := os.Hostname()
	if err != nil {
		log.Printf("WARN: pool pressure alert is not keyed per replica: %v", err)
	}
	monitor.SetReplica(replica)
	monitor.SetLeadership(service.NewLeadership(leaderLock(sqlStore, poolAlertSweepLockID)))
	go monitor.Run(context.Background())
	return monitor
}
