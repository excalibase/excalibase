package service

import (
	"context"
	"log"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// unschedulableRestoreLimit is how long a restored cluster's pods may find no
// node before the restore gives up. The capacity check before it cannot see
// restores and creates admitted at the same moment.
const unschedulableRestoreLimit = 5 * time.Minute

// placementWatch fails once a restore's pods have had no node for the whole
// limit; it is asked once a poll. An in-place restore is not watched: giving up
// there rolls the database back.
func (a *K8sBackupAdapter) placementWatch(namespace string) func(context.Context) error {
	var unplaced time.Duration
	return func(ctx context.Context) error {
		if !a.hasUnschedulablePod(ctx, namespace) {
			unplaced = 0
			return nil
		}
		if unplaced += a.poller.Interval; unplaced >= unschedulableRestoreLimit {
			log.Printf("restore into %s: pods unschedulable for %s", namespace, unplaced)
			return errNotEnoughCapacity
		}
		return nil
	}
}

// stillRecovering says why to stop waiting for a cluster with no ready
// instance yet, or nil to keep waiting.
func (a *K8sBackupAdapter) stillRecovering(ctx context.Context, namespace, cluster string,
	giveUp []func(context.Context) error) error {
	if err := a.recoveryMissedTarget(ctx, namespace, cluster); err != nil {
		return err
	}
	for _, check := range giveUp {
		if err := check(ctx); err != nil {
			return err
		}
	}
	return nil
}

// hasUnschedulablePod reports whether the scheduler found no node for a pod of
// the namespace. A failed listing proves nothing, so it reports none.
func (a *K8sBackupAdapter) hasUnschedulablePod(ctx context.Context, namespace string) bool {
	pods, err := a.k8sClient.GetPods(ctx, namespace, "")
	if err != nil {
		log.Printf("restore: list pods of %s: %v", namespace, err)
		return false
	}
	return slices.ContainsFunc(pods, k8s.Unschedulable)
}
