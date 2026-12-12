package provisioner

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// setHibernation flips the hibernation annotation, re-reading the Cluster and
// trying again when the API server refuses the write on a stale
// resourceVersion. The operator writes the same object throughout a pause and
// a resume, so losing that race is ordinary rather than exceptional — a
// conflict says nothing about the cluster, only that our copy was old. A
// conflict that never clears is still a failure: the annotation was not set,
// so neither a pause nor a resume may be reported as started.
func (p *PostgreSQLProvisioner) setHibernation(ctx context.Context, namespace, projectID, value string) error {
	clusterName := domain.NewInfraNames(projectID).PostgresCluster()
	var err error
	for attempt := 0; attempt < hibernationFlipAttempts; attempt++ {
		if err = p.flipHibernation(ctx, namespace, clusterName, value); err == nil {
			return nil
		}
		if !apierrors.IsConflict(err) {
			return err
		}
	}
	return err
}

// hibernationFlipAttempts bounds the read-modify-write retries. Each attempt
// reads the object afresh, so the only way to keep conflicting is an operator
// writing faster than we can submit; a handful of tries separates that from
// the ordinary single lost race.
const hibernationFlipAttempts = 5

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
	wasHibernated := annotations[hibernationAnnotation] == hibernationOn
	annotations[hibernationAnnotation] = value
	cluster.SetAnnotations(annotations)
	if value == hibernationOff && wasHibernated {
		// Only a hibernated cluster's pods are created afresh on wake; a retried
		// Resume on a running cluster must not change its spec and roll it.
		cluster, _ = k8s.WithFastWakeProbes(cluster)
	}
	annotations[hibernationAnnotation] = value
	cluster.SetAnnotations(annotations)
	if err := p.client.UpdateCRD(ctx, k8s.CNPGClusterGVR, namespace, cluster); err != nil {
		return fmt.Errorf("update cluster hibernation=%s: %w", value, err)
	}
	return nil
}
