package service

import (
	"context"
	"fmt"
	"log"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const stillConflictingFmt = "update cluster %s: still conflicting after %d attempts"

// SmartShutdownReport is what one pass over the Postgres projects did.
type SmartShutdownReport struct {
	Updated int
	Failed  []error
}

// ReconcileSmartShutdown gives every existing Postgres cluster the short wait a
// new one is built with (EXC-1086). It restarts nothing.
func (s *ProvisioningService) ReconcileSmartShutdown(ctx context.Context) SmartShutdownReport {
	var report SmartShutdownReport
	if s.k8sClient == nil || s.dockerClient != nil {
		return report
	}
	instances, err := s.store.FindAll()
	if err != nil {
		report.Failed = append(report.Failed, fmt.Errorf(listProjectsFailed, err))
		return report
	}
	for _, inst := range instances {
		if !hasCluster(inst) || inst.DeploymentMode == domain.ModeDocker {
			continue
		}
		updated, err := s.reconcileSmartShutdownOf(ctx, inst)
		if err != nil {
			report.Failed = append(report.Failed, fmt.Errorf(errProjectFmt, inst.ProjectID, err))
		}
		if updated {
			report.Updated++
		}
	}
	return report
}

func (s *ProvisioningService) reconcileSmartShutdownOf(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	name := inst.Infra.PostgresCluster()
	for attempt := 0; attempt < clusterUpdateAttempts; attempt++ {
		cluster, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, name)
		if err != nil {
			return false, fmt.Errorf(errGetCRDFmt, err)
		}
		changed, differs := k8s.WithSmartShutdown(cluster)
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
	return false, fmt.Errorf(stillConflictingFmt, name, clusterUpdateAttempts)
}

func logSmartShutdown(report SmartShutdownReport) {
	for _, failure := range report.Failed {
		log.Printf("ERROR: smart shutdown reconcile: %v", failure)
	}
	if report.Updated > 0 {
		log.Printf("smart shutdown reconcile: %d cluster(s) updated", report.Updated)
	}
}
