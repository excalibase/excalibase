package service

import (
	"context"
	"fmt"
	"log"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// PublicCertNameReport is what one pass over the Postgres projects did.
type PublicCertNameReport struct {
	Updated int
	Failed  []error
}

// publicDatabaseNames is what the Postgres provisioner tells: the public name a project's server certificate carries.
type publicDatabaseNames interface {
	ServerAltDNSNames(projectID string) ([]string, error)
}

var _ publicDatabaseNames = (*provisioner.PostgreSQLProvisioner)(nil)

// withPublicCertName is the cluster with the project's public name on its certificate, and whether it lacked it.
func (s *ProvisioningService) withPublicCertName(cluster *unstructured.Unstructured, projectID string) (*unstructured.Unstructured, bool, error) {
	if s.factory == nil {
		return cluster, false, nil
	}
	postgres, _ := s.factory.Get(domain.PostgreSQL)
	named, ok := postgres.(publicDatabaseNames)
	if !ok {
		return cluster, false, nil
	}
	names, err := named.ServerAltDNSNames(projectID)
	if err != nil {
		return nil, false, err
	}
	return k8s.WithServerAltDNSNames(cluster, names)
}

// ReconcilePublicCertNames gives every Postgres cluster whose certificate lacks its project's public name that
// name (EXC-1097: promoted replicas were made without it, and verify-full failed against them).
func (s *ProvisioningService) ReconcilePublicCertNames(ctx context.Context) PublicCertNameReport {
	var report PublicCertNameReport
	if s.k8sClient == nil || s.dockerClient != nil {
		return report
	}
	instances, err := s.store.FindAll()
	if err != nil {
		report.Failed = append(report.Failed, fmt.Errorf(listProjectsFailed, err))
		return report
	}
	for _, inst := range instances {
		if !hasCluster(inst) || inst.DeploymentMode == domain.ModeDocker || inst.IsReadReplica() {
			continue
		}
		updated, err := s.reconcilePublicCertNameOf(ctx, inst)
		if err != nil {
			report.Failed = append(report.Failed, fmt.Errorf(errProjectFmt, inst.ProjectID, err))
		}
		if updated {
			report.Updated++
		}
	}
	return report
}

func (s *ProvisioningService) reconcilePublicCertNameOf(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	name := inst.Infra.PostgresCluster()
	for attempt := 0; attempt < clusterUpdateAttempts; attempt++ {
		cluster, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, name)
		if err != nil {
			return false, fmt.Errorf(errGetCRDFmt, err)
		}
		changed, differs, err := s.withPublicCertName(cluster, inst.ProjectID)
		if err != nil || !differs {
			return false, err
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

func logPublicCertNames(report PublicCertNameReport) {
	for _, failure := range report.Failed {
		log.Printf("ERROR: public certificate name reconcile: %v", failure)
	}
	if report.Updated > 0 {
		log.Printf("public certificate name reconcile: %d cluster(s) given their public name", report.Updated)
	}
}
