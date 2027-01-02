package provisioner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// clusterStatus is the part of a Cluster the operator writes.
const clusterStatus = "status"

// waitForClusterReady polls the Cluster status until the primary is
// ready. CNPG leaves status.phase at "Cluster in healthy state" while
// hibernated, so the phase is not a usable signal: readiness is
// status.readyInstances >= 1 with the hibernation condition cleared.
func (p *PostgreSQLProvisioner) waitForClusterReady(ctx context.Context, namespace, clusterName string) error {
	deadline := time.Now().Add(p.resumeTimeout)
	for time.Now().Before(deadline) {
		cluster, err := p.client.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, clusterName)
		if err == nil && k8s.ClusterWarmFenced(cluster) {
			return fmt.Errorf("cluster %s: %w", clusterName, ErrClusterFenced)
		}
		if err == nil && clusterPrimaryReady(cluster) {
			return nil
		}
		if looksOnce(ctx) {
			return errors.Join(fmt.Errorf("%w: cluster %s is not ready", ErrNotYet, clusterName), err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(p.resumePoll):
		}
	}
	return fmt.Errorf("cluster %s did not become ready within %v after resume", clusterName, p.resumeTimeout)
}

func clusterPrimaryReady(cluster *unstructured.Unstructured) bool {
	ready, _, _ := unstructured.NestedInt64(cluster.Object, clusterStatus, "readyInstances")
	return ready >= 1 && !clusterHibernated(cluster)
}

func clusterHibernated(cluster *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(cluster.Object, clusterStatus, "conditions")
	for _, raw := range conditions {
		condition, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if condition["type"] == hibernationCondition && condition["status"] == "True" {
			return true
		}
	}
	return false
}

func (p *PostgreSQLProvisioner) GetStatus(ctx context.Context, namespace, projectID string) (*ProvisioningStatus, error) {
	names := domain.NewInfraNames(projectID)
	ready, err := p.client.IsPodReady(ctx, namespace, names.PostgresPrimaryPod())
	if err != nil {
		return &ProvisioningStatus{Phase: "Unknown", Message: err.Error()}, nil
	}
	if ready {
		return &ProvisioningStatus{Phase: PhaseRunning, Ready: true}, nil
	}
	// No ready primary on purpose is asleep, not pending (EXC-994).
	cluster, err := p.client.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, names.PostgresCluster())
	if err == nil && k8s.ClusterAsleep(cluster) {
		return &ProvisioningStatus{Phase: PhaseAsleep, Ready: false}, nil
	}
	return &ProvisioningStatus{Phase: PhasePending, Ready: false}, nil
}
