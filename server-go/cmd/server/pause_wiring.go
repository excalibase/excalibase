package main

import (
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// wirePauseService attaches what a pause and resume consult and report to. A
// nil announcer is the platform with no message bus: a completed pause then
// tells the engine's realtime sockets nothing (EXC-293).
func wirePauseService(pauseSvc *service.PauseService, cfg config.AppConfig, instances storage.InstanceStore,
	sqlStore storage.PlatformStore, announcer service.StandingAnnouncer, catchUp *suspensionCatchUp,
	returnPlans service.RestorePlanSource) {
	// EXC-1273: a resume can set a removed single-host database up again, sized by its plan.
	pauseSvc.SetDatabaseReturnPlans(returnPlans)
	pauseSvc.SetOrgGuard(newOrgGuard(cfg.ProvisioningReplicas, instances, sqlStore))
	if announcer != nil {
		pauseSvc.SetStandingAnnouncer(announcer)
		catchUp.replayAlso(pauseSvc)
	}
}
