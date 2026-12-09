package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// logPlanSweepInterval bounds how long a new or restored project's logs keep
// the platform retention before its namespace carries its plan (EXC-659).
const logPlanSweepInterval = time.Minute

// startLogPlanSweep keeps each project's logs for its plan where Kubernetes
// runs the projects; it returns how many sweeps it started.
func startLogPlanSweep(ctx context.Context, cfg config.AppConfig, provSvc *service.ProvisioningService, kube k8s.KubeClient) int {
	plans, ok := kube.(service.NamespacePlans)
	if !ok || cfg.ProvisionerMode == singleHostMode {
		log.Printf("log retention per plan: off, projects do not run on Kubernetes")
		return 0
	}
	provSvc.SetLogRetention(cfg.LogRetention, plans)
	go provSvc.RunLogPlanSweep(ctx, logPlanSweepInterval)
	log.Printf("log retention per plan: %s by default, %v by plan", cfg.LogRetention.Default, cfg.LogRetention.ByPlan)
	return 1
}
