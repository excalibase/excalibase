package provisioner

import (
	"context"
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// WarmPoolGate flips hibernation on a database the serverless warm pool manages
// (EXC-994): under the disk's lease and through the pool's token-guarded writer,
// so a pause or resume never races a sleep or wake in flight.
type WarmPoolGate interface {
	Manages(cluster *unstructured.Unstructured) bool
	SetHibernation(ctx context.Context, cluster *unstructured.Unstructured, value string) error
	// Wake brings a database asleep in the pool back at its full size: the
	// pool's own wake, under the disk's lease. A resume of it lands here.
	Wake(ctx context.Context, cluster *unstructured.Unstructured) error
}

// SetWarmPoolGate routes hibernation of pooled databases through the warm pool.
// Only the boot calls it, and only while the pool's flag is on.
func (p *PostgreSQLProvisioner) SetWarmPoolGate(gate WarmPoolGate) { p.warmPool = gate }

// flipHibernation sets the hibernation annotation on a Cluster it reads afresh;
// a Cluster the warm pool manages is flipped through the pool instead.
//
// A resume of a database asleep in the pool keeps no fence it could lift, so it
// is the pool's wake. Without the pool it is refused before anything is
// written: turning hibernation off would start a fenced pod outside the pool's
// lease and budget, and the database still could not serve (review of PR 1004).
func (p *PostgreSQLProvisioner) flipHibernation(ctx context.Context, namespace, clusterName, value string) error {
	cluster, err := p.client.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, clusterName)
	if err != nil {
		return fmt.Errorf("get cluster for hibernation=%s: %w", value, err)
	}
	if value == hibernationOff && k8s.ClusterWarmFenced(cluster) {
		if p.warmPool == nil {
			return fmt.Errorf("cluster %s: %w", clusterName, ErrClusterFenced)
		}
		return p.warmPool.Wake(ctx, cluster)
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

// undoPauseBackupSuspend hands the nightly backup back after a pause that did
// not hibernate: the database still serves. A database the warm pool owns keeps
// it off: the pool holds the disk's lease, so its step in flight decides the
// schedule, or the database is asleep in the pool and runs no Postgres (review
// of PR 1004, round 3).
func (p *PostgreSQLProvisioner) undoPauseBackupSuspend(ctx context.Context, namespace, projectID string, pauseErr error) error {
	if p.warmPoolOwnsBackups(ctx, namespace, projectID, pauseErr) {
		return pauseErr
	}
	if undoErr := k8s.SetScheduledBackupSuspended(context.WithoutCancel(ctx), p.client, namespace, projectID, false); undoErr != nil {
		return errors.Join(pauseErr, fmt.Errorf("restore nightly backup: %w", undoErr))
	}
	return pauseErr
}

// warmPoolOwnsBackups reports whether the warm pool decides the nightly backup.
// A cluster it cannot read is treated as serving, as before the pool existed.
func (p *PostgreSQLProvisioner) warmPoolOwnsBackups(ctx context.Context, namespace, projectID string, pauseErr error) bool {
	if errors.Is(pauseErr, storage.ErrWarmDiskLeased) {
		return true
	}
	cluster, err := p.client.GetCRD(context.WithoutCancel(ctx), k8s.CNPGClusterGVR, namespace, domain.NewInfraNames(projectID).PostgresCluster())
	return err == nil && k8s.ClusterWarmFenced(cluster)
}
