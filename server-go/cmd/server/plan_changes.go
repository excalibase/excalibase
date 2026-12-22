package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	planChangeLockID   int64 = 0x706c_616e_6368_1086
	planChangeInterval       = time.Minute
)

// startPlanChanges makes the plan changes owners planned for later (EXC-1086);
// one replica runs it. Its caller has ruled out a single host.
func startPlanChanges(sqlStore storage.PlatformStore, provSvc *service.ProvisioningService) func() {
	log.Printf("Planned plan changes started (every %s; leader only)", planChangeInterval)
	return provSvc.StartPlanChanges(context.Background(), service.NewLeadership(leaderLock(sqlStore, planChangeLockID)), planChangeInterval)
}
