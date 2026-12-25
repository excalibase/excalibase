package service

import (
	"context"
	"fmt"
	"log"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

const errUpdateClusterFmt = "update cluster %s: %w"

// memoryGuardsPerPass is how many databases one pass changes, so a new default
// reaches the running ones a few at a time and a bad one can still be stopped.
const memoryGuardsPerPass = 5

// MemoryGuardReport is what one pass over the Postgres projects did.
type MemoryGuardReport struct {
	// Updated counts databases the pass moved to their plan's memory guard.
	Updated int
	Failed  []error
}

// ReconcileMemoryGuards gives every existing Postgres database the memory guard
// its plan names (bug 56: a 512Mi database was killed for memory by a few
// busy sessions). A new database and a plan change already render it; this
// reaches the databases made before, and does it without restarting any: on
// Kubernetes the cluster's spec gains settings that all reload (CloudNativePG
// rolls pods only for a setting that needs a restart), on a single host the
// running server is sent ALTER SYSTEM and a reload. A tenant's own jit is never
// overwritten. Plans of 2Gi or more are not touched. A pass changes at most
// memoryGuardsPerPass databases; the rest follow at later passes.
func (s *ProvisioningService) ReconcileMemoryGuards(ctx context.Context) MemoryGuardReport {
	var report MemoryGuardReport
	if s.dockerClient == nil && s.k8sClient == nil {
		return report
	}
	instances, err := s.store.FindAll()
	if err != nil {
		report.Failed = append(report.Failed, fmt.Errorf(listProjectsFailed, err))
		return report
	}
	for _, inst := range instances {
		if report.Updated == memoryGuardsPerPass {
			break
		}
		var updated bool
		var err error
		switch {
		case s.dockerClient != nil:
			if hostPostgresRunning(inst) {
				updated, err = s.guardHostPostgres(ctx, inst)
			}
		case hasCluster(inst):
			updated, err = s.guardClusterOf(ctx, inst)
		}
		if err != nil {
			report.Failed = append(report.Failed, fmt.Errorf(errProjectFmt, inst.ProjectID, err))
		}
		if updated {
			report.Updated++
		}
	}
	return report
}

// hostPostgresRunning is a single-host Postgres (or DocumentDB) project whose
// container is up to be reached: not MySQL, not paused, not being built or removed.
func hostPostgresRunning(inst *domain.DatabaseInstance) bool {
	return inst != nil && inst.DBType != domain.MySQL && inst.DeploymentMode == domain.ModeDocker &&
		!inst.NoDatabase && inst.Status == string(domain.StatusActive)
}

func (s *ProvisioningService) guardHostPostgres(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	plan, err := s.tierConfig(ctx, inst.Tier)
	if err != nil {
		return false, err
	}
	return provisioner.NewDockerPostgreSQLProvisioner(s.dockerClient).SetMemoryGuard(ctx, inst.Namespace, plan)
}

// guardClusterOf reads the memory the cluster itself runs with, not the plan's
// table row, so what is guarded is what is running.
func (s *ProvisioningService) guardClusterOf(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	name := inst.Infra.PostgresCluster()
	for attempt := 0; attempt < clusterUpdateAttempts; attempt++ {
		cluster, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, name)
		if err != nil {
			return false, fmt.Errorf(errReadClusterFmt, name, err)
		}
		changed, differs := k8s.WithClusterMemoryGuard(cluster)
		if !differs {
			return false, nil
		}
		err = s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, changed)
		if err == nil {
			return true, nil
		}
		if !apierrors.IsConflict(err) {
			return false, fmt.Errorf(errUpdateClusterFmt, name, err)
		}
	}
	return false, fmt.Errorf("update cluster %s: still conflicting after %d attempts", name, clusterUpdateAttempts)
}

func logMemoryGuards(report MemoryGuardReport) {
	for _, failure := range report.Failed {
		log.Printf("ERROR: memory guard reconcile: %v", failure)
	}
	if report.Updated > 0 {
		log.Printf("memory guard reconcile: %d database(s) moved to their plan's memory guard", report.Updated)
	}
}
