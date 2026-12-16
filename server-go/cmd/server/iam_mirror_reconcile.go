package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// iamMirrorReconcileTimeout bounds one run; the run retries until then, and the next start tries again.
const iamMirrorReconcileTimeout = 5 * time.Minute

type iamMirrorReconciler interface {
	ReconcileIAMMirror(ctx context.Context) (pgstore.IAMDrift, error)
}

// reconcileStoreIAMMirror brings the IAM mirror of org_members up to date before the server
// listens. The policy gate answers every request and a member with no mirror attachment is
// refused, so a mirror that is missing rows must stop the start rather than lock members out of
// a running server. A store with no mirror (no Postgres) has nothing to do.
func reconcileStoreIAMMirror(ctx context.Context, sqlStore storage.PlatformStore) error {
	reconciler, ok := sqlStore.(iamMirrorReconciler)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, iamMirrorReconcileTimeout)
	defer cancel()
	return reconcileIAMMirrorBeforeServing(ctx, reconciler)
}

func reconcileIAMMirrorBeforeServing(ctx context.Context, reconciler iamMirrorReconciler) error {
	drift, err := reconciler.ReconcileIAMMirror(ctx)
	metrics.IAMMirrorDrift(metrics.IAMMirrorMissing, drift.Missing)
	metrics.IAMMirrorDrift(metrics.IAMMirrorStale, drift.Stale)
	if err != nil {
		outcome := metrics.IAMMirrorFailed
		if errors.Is(err, pgstore.ErrIAMMirrorIncomplete) {
			outcome = metrics.IAMMirrorIncomplete
		}
		metrics.IAMMirrorReconciled(outcome)
		log.Printf("ERROR: IAM mirror reconcile %s after repairing %d missing and %d stale; not starting, members would be refused: %v",
			outcome, drift.Missing, drift.Stale, err)
		return fmt.Errorf("IAM mirror reconcile %s: %w", outcome, err)
	}
	metrics.IAMMirrorReconciled(metrics.IAMMirrorOK)
	log.Printf("IAM mirror reconcile: repaired %d missing and %d stale mirror attachments", drift.Missing, drift.Stale)
	return nil
}
