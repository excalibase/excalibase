package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type countingReconciler struct{ passes atomic.Int32 }

func (*countingReconciler) Available() bool { return true }
func (c *countingReconciler) ReconcileServerSites(context.Context) error {
	c.passes.Add(1)
	return nil
}

type fixedLock struct{ leads bool }

type heldLease struct{}

func (heldLease) Release(context.Context) error { return nil }
func (heldLease) Valid(context.Context) bool    { return true }

func (l fixedLock) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	if !l.leads {
		return nil, false, nil
	}
	return heldLease{}, true, nil
}

// The reconcile writes Cloudflare KV with no lease of its own, so two replicas
// running it can overwrite a route a deploy just published.
func TestServerSitesSweepRunsOnlyOnTheLeader(t *testing.T) {
	leader, follower := &countingReconciler{}, &countingReconciler{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runServerSitesSweep(ctx, leader, service.NewLeadership(fixedLock{leads: true}), time.Millisecond)
	runServerSitesSweep(ctx, follower, service.NewLeadership(fixedLock{leads: false}), time.Millisecond)

	deadline := time.Now().Add(5 * time.Second)
	for leader.passes.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if leader.passes.Load() < 3 {
		t.Fatalf("leader reconciled %d times, want repeated passes", leader.passes.Load())
	}
	if got := follower.passes.Load(); got != 0 {
		t.Fatalf("follower reconciled %d times, want 0", got)
	}
}
