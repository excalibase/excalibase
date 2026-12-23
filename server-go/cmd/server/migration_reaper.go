package main

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// migrationReapLockID is the leader claim of the loop that settles migrations whose pod died (EXC-1155).
const migrationReapLockID int64 = 0x6d69_6772_5265_6170

// migrationShutdownWait is how long a stopping pod waits for the migrations it runs. A longer one is left going: its
// heartbeat ends with the process, and the reaper on the leader ends its database sessions and settles its record.
const migrationShutdownWait = 20 * time.Second

// startMigrationReaper settles the migrations an earlier pod left RUNNING, on the leading replica only.
func startMigrationReaper(sqlStore storage.PlatformStore, svc *service.MigrationService) func() {
	if svc == nil {
		return func() { /* no migration service here: nothing runs in the background */ }
	}
	leader := service.NewLeadership(leaderLock(sqlStore, migrationReapLockID))
	stop := svc.StartReaper(context.Background(), leader, service.ReapInterval)
	return func() {
		stop()
		_ = leader.Close(context.Background())
	}
}

// waitForMigrationRuns holds a stopping pod for the migrations it runs, up to migrationShutdownWait.
func waitForMigrationRuns(svc *service.MigrationService) func() {
	if svc == nil {
		return func() { /* no migration service here: no runs to wait for */ }
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), migrationShutdownWait)
		defer cancel()
		if !svc.WaitForRuns(ctx) {
			log.Printf("WARN: shutdown: migrations still running after %s are left to the reaper", migrationShutdownWait)
		}
	}
}

// releaseTogether runs the releases side by side and returns when all have: a stopping pod's waits must not add up
// past backgroundStopLimit.
func releaseTogether(releases ...func()) func() {
	return func() {
		var running sync.WaitGroup
		for _, release := range releases {
			running.Add(1)
			go func() {
				defer running.Done()
				release()
			}()
		}
		running.Wait()
	}
}

// releaseAll runs each release in turn.
func releaseAll(releases ...func()) func() {
	return func() {
		for _, release := range releases {
			release()
		}
	}
}
