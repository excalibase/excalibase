package main

import (
	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// wirePauseService attaches what a pause and resume consult and report to. A
// nil announcer is the platform with no message bus: a completed pause then
// tells the engine's realtime sockets nothing (EXC-293).
func wirePauseService(pauseSvc *service.PauseService, cfg config.AppConfig, instances storage.InstanceStore,
	sqlStore storage.PlatformStore, announcer service.StandingAnnouncer, catchUp *suspensionCatchUp,
	returnPlans service.RestorePlanSource) {
	// EXC-1273: a resume can set a removed single-host database up again, sized by its plan.
	pauseSvc.SetDatabaseReturnPlans(returnPlans)
	pauseSvc.SetLeaseConns(pgstore.LifecycleLockConns(cfg.PlatformDBMaxConns))
	pauseSvc.SetOrgGuard(newOrgGuard(cfg.ProvisioningReplicas, instances, sqlStore))
	// EXC-1260: a deletion that belongs to an account deletion does not wait for a customer who is leaving.
	if sqlStore != nil {
		pauseSvc.SetAccountDeletions(accountdelete.NewPostgresStore(sqlStore.DB()))
	}
	if announcer != nil {
		pauseSvc.SetStandingAnnouncer(announcer)
		catchUp.replayAlso(pauseSvc)
	}
}
