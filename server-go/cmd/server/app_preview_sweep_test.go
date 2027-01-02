package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

func TestAppPreviewSweepUsesItsOwnLock(t *testing.T) {
	for name, other := range map[string]int64{"site previews": previewSweepLockID, "custom domains": hostnameSweepLockID, "app rollouts": appRolloutSweepLockID} {
		if appPreviewSweepLockID == other {
			t.Errorf("the app preview sweep shares its advisory key with %s: only one would run", name)
		}
	}
}

type countingSweep struct{ passes atomic.Int32 }

func (c *countingSweep) Sweep(context.Context) apppreviews.SweepReport {
	c.passes.Add(1)
	return apppreviews.SweepReport{}
}

// Two replicas share one database: a sweep removes containers, so one replica leads it.
func TestAppPreviewSweepRunsOnOneOfTwoReplicas(t *testing.T) {
	database := locktest.NewSource()
	var first, second countingSweep
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runAppPreviewSweep(ctx, &first, service.NewLeadership(database.Lock(appPreviewSweepLockID)), time.Millisecond, mayRemoveNow)
	runAppPreviewSweep(ctx, &second, service.NewLeadership(database.Lock(appPreviewSweepLockID)), time.Millisecond, mayRemoveNow)
	deadline := time.Now().Add(5 * time.Second)
	for first.passes.Load()+second.passes.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if first.passes.Load() > 0 && second.passes.Load() > 0 {
		t.Fatalf("both replicas swept: %d and %d passes", first.passes.Load(), second.passes.Load())
	}
	if first.passes.Load()+second.passes.Load() < 3 {
		t.Fatalf("the leader swept %d times, want repeated passes", first.passes.Load()+second.passes.Load())
	}
}

func mayRemoveNow(context.Context) error { return nil }
