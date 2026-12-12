package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// logPlanSweepLockID leads the log plan sweep across replicas.
const logPlanSweepLockID int64 = 0x6168_0acb_106c_0659

// logPlanSweepInterval bounds how long a new or restored project's logs keep
// the platform retention before its namespace carries its plan (EXC-659).
const logPlanSweepInterval = time.Minute

// startLogPlanSweep keeps each project's logs for its plan where Kubernetes
// runs the projects and LOG_RETENTION or LOG_RETENTION_BY_PLAN says what Loki
// keeps; one replica, the leader, labels the namespaces. It returns how many
// sweeps it started.
func startLogPlanSweep(ctx context.Context, cfg config.AppConfig, provSvc *service.ProvisioningService, kube k8s.KubeClient, lock storage.LeaderLock) int {
	plans, ok := kube.(service.NamespacePlans)
	if !ok || cfg.ProvisionerMode == singleHostMode {
		log.Printf("log retention per plan: off, projects do not run on Kubernetes")
		return 0
	}
	if !cfg.LogRetention.Configured {
		log.Printf("log retention per plan: off, LOG_RETENTION and LOG_RETENTION_BY_PLAN are not set")
		return 0
	}
	provSvc.SetLogRetention(cfg.LogRetention, plans)
	runLeading(ctx, service.NewLeadership(lock), logPlanSweepInterval, func(ctx context.Context) {
		written, err := provSvc.SyncLogPlans(ctx)
		if err != nil {
			log.Printf("log plan sweep: %v", err)
		} else if written > 0 {
			log.Printf("log plan sweep: labelled %d project namespaces", written)
		}
	})
	log.Printf("log retention per plan: %s by default, %v by plan", cfg.LogRetention.Default, cfg.LogRetention.ByPlan)
	return 1
}
