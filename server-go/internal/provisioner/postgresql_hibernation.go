package provisioner

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// WarmPoolGate flips hibernation on a database the serverless warm pool manages
// (EXC-994): under the disk's lease and through the pool's token-guarded writer,
// so a pause or resume never races a sleep or wake in flight.
type WarmPoolGate interface {
	Manages(cluster *unstructured.Unstructured) bool
	SetHibernation(ctx context.Context, cluster *unstructured.Unstructured, value string) error
}

// SetWarmPoolGate routes hibernation of pooled databases through the warm pool.
// Only the boot calls it, and only while the pool's flag is on.
func (p *PostgreSQLProvisioner) SetWarmPoolGate(gate WarmPoolGate) { p.warmPool = gate }

// flipHibernation sets the hibernation annotation on a Cluster it reads afresh;
// a Cluster the warm pool manages is flipped through the pool instead.
func (p *PostgreSQLProvisioner) flipHibernation(ctx context.Context, namespace, clusterName, value string) error {
	cluster, err := p.client.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, clusterName)
	if err != nil {
		return fmt.Errorf("get cluster for hibernation=%s: %w", value, err)
	}
	if p.warmPool != nil && p.warmPool.Manages(cluster) {
		return p.warmPool.SetHibernation(ctx, cluster, value)
	}
	annotations := cluster.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[hibernationAnnotation] = value
	cluster.SetAnnotations(annotations)
	if err := p.client.UpdateCRD(ctx, k8s.CNPGClusterGVR, namespace, cluster); err != nil {
		return fmt.Errorf("update cluster hibernation=%s: %w", value, err)
	}
	return nil
}
