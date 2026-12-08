package main

import (
	"context"
	"errors"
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

// startIAMMirrorReconcile repairs the IAM mirror of org_members in the
// background, on every start and with no flag: nothing reads the mirror yet,
// and it must be right before something does. A failure is logged and never
// stops the server.
func startIAMMirrorReconcile(sqlStore storage.PlatformStore) func() {
	reconciler, ok := sqlStore.(iamMirrorReconciler)
	if !ok {
		return func() {
			// no Postgres store, so there is no mirror
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), iamMirrorReconcileTimeout)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runIAMMirrorReconcile(ctx, reconciler)
	}()
	return func() {
		cancel()
		<-done
	}
}

func runIAMMirrorReconcile(ctx context.Context, reconciler iamMirrorReconciler) {
	drift, err := reconciler.ReconcileIAMMirror(ctx)
	metrics.IAMMirrorDrift(metrics.IAMMirrorMissing, drift.Missing)
	metrics.IAMMirrorDrift(metrics.IAMMirrorStale, drift.Stale)
	if err != nil {
		outcome := metrics.IAMMirrorFailed
		if errors.Is(err, pgstore.ErrIAMMirrorIncomplete) {
			outcome = metrics.IAMMirrorIncomplete
		}
		metrics.IAMMirrorReconciled(outcome)
		log.Printf("WARN: IAM mirror reconcile %s after repairing %d missing and %d stale, the server keeps running: %v",
			outcome, drift.Missing, drift.Stale, err)
		return
	}
	metrics.IAMMirrorReconciled(metrics.IAMMirrorOK)
	log.Printf("IAM mirror reconcile: repaired %d missing and %d stale mirror attachments", drift.Missing, drift.Stale)
}
