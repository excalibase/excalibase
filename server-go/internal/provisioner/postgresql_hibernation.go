package provisioner

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// setHibernation flips the hibernation annotation, re-reading the Cluster and
// trying again when the API server refuses the write on a stale
// resourceVersion. The operator writes the same object throughout a pause and
// a resume, so losing that race is ordinary rather than exceptional — a
// conflict says nothing about the cluster, only that our copy was old. A
// conflict that never clears is still a failure: the annotation was not set,
// so neither a pause nor a resume may be reported as started.
func (p *PostgreSQLProvisioner) setHibernation(ctx context.Context, namespace, clusterName, value string) error {
	cluster, lastRestorable := domain.NewInfraNames(clusterName).PostgresCluster(), ""
	if value == hibernationOn {
		lastRestorable = p.lastRestorable(ctx, namespace, cluster)
	}
	var err error
	for attempt := 0; attempt < hibernationFlipAttempts; attempt++ {
		if err = p.flipHibernation(ctx, namespace, cluster, value, lastRestorable); err == nil {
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
	// Wake brings a database asleep in the pool back at its full size: the
	// pool's own wake, under the disk's lease. A resume of it lands here.
	Wake(ctx context.Context, cluster *unstructured.Unstructured) error
	// PoolAnnotations are the annotations the pool keeps on a Cluster it
	// manages: a re-apply of the Cluster must carry them over (EXC-995).
	PoolAnnotations() []string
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
func (p *PostgreSQLProvisioner) flipHibernation(ctx context.Context, namespace, clusterName, value, lastRestorable string) error {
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
	wasHibernated := annotations[hibernationAnnotation] == hibernationOn
	annotations[hibernationAnnotation] = value
	if value == hibernationOff || !wasHibernated {
		// A pause tried again finds the database stopped and has nothing newer to note: the first note stays.
		k8s.NoteLastRestorable(annotations, lastRestorable)
	}
	cluster.SetAnnotations(annotations)
	if value == hibernationOff && wasHibernated {
		// Only a hibernated cluster's pods are created afresh on wake; a retried
		// Resume on a running cluster must not change its spec and roll it.
		cluster, _ = k8s.WithFastWakeProbes(cluster)
		cluster, _ = k8s.WithLivenessKillGrace(cluster)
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

// applyCluster creates or re-applies the database's Cluster, keeping the pool's
// state on one it manages.
func (p *PostgreSQLProvisioner) applyCluster(ctx context.Context, namespace string, cluster *unstructured.Unstructured) error {
	if err := p.keepPoolState(ctx, namespace, cluster); err != nil {
		return err
	}
	if err := p.client.ApplyCRD(ctx, k8s.CNPGClusterGVR, namespace, cluster); err != nil {
		return fmt.Errorf("deploy cluster CRD: %w", err)
	}
	return nil
}

// keepPoolState carries the pool's annotations from a live Cluster the pool
// manages onto the one about to be applied, with the version it read: a
// re-apply then neither lifts a sleeping database's fence nor drops its lease
// token, and a pool write in between makes it conflict instead of being lost
// (EXC-995). Without the pool, or for a Cluster it does not manage, nothing is
// read or changed.
func (p *PostgreSQLProvisioner) keepPoolState(ctx context.Context, namespace string, desired *unstructured.Unstructured) error {
	if p.warmPool == nil {
		return nil
	}
	exists, err := p.client.CRDExists(ctx, k8s.CNPGClusterGVR, namespace, desired.GetName())
	if err != nil || !exists {
		return err
	}
	live, err := p.client.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, desired.GetName())
	if err != nil {
		return fmt.Errorf("read cluster %s before re-applying it: %w", desired.GetName(), err)
	}
	if !p.warmPool.Manages(live) {
		return nil
	}
	annotations := desired.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	for _, key := range p.warmPool.PoolAnnotations() {
		if value, held := live.GetAnnotations()[key]; held {
			annotations[key] = value
		}
	}
	desired.SetAnnotations(annotations)
	desired.SetResourceVersion(live.GetResourceVersion())
	return nil
}
