package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// startInterruptedWork finishes the pauses, resumes and deletions a stopped server left half done (EXC-1479). It
// runs on every server: the project's lease lets one of them work.
func startInterruptedWork(store storage.InstanceStore, deletions service.InterruptedDeletions, pauses *service.PauseService, orgDeletes func(context.Context)) func() {
	work := service.NewInterruptedWork(store, nil, nil, deletions)
	if pauses != nil {
		work = service.NewInterruptedWork(store, pauses, pauses, deletions)
	}
	work.SetOrgDeletes(orgDeletes)
	return work.Start(context.Background())
}

// wireOrgRevoke gives the revoke of an org the suspension of its owner and the saved orders of its delete.
func wireOrgRevoke(adminHandler *handler.AdminHandler, suspensions handler.OwnerSuspender, sqlStore storage.PlatformStore) {
	adminHandler.SetOwnerSuspender(suspensions)
	adminHandler.SetOrgDeleteOrders(pgstore.NewAdminConsole(sqlStore.DB()).OrgDeletesOrdered, func(key int64) storage.LeaderLock { return leaderLock(sqlStore, key) })
}

// roomLockOf is the platform database's lock for counting free pod places, nil when the store has none.
func roomLockOf(store storage.PlatformStore) func(ctx context.Context, key string) (func(), error) {
	if locker, ok := store.(storagesvc.ProjectLocker); ok {
		return locker.LockProject
	}
	return nil
}
