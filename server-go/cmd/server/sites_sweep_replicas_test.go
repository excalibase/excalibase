package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

// Two replicas share one database: the preview and custom-domain sweeps call
// Cloudflare and remove previews, so only the replica that leads may run them.
func TestSitesSweepsRunOnOneOfTwoReplicas(t *testing.T) {
	for name, key := range map[string]int64{"previews": previewSweepLockID, "hostnames": hostnameSweepLockID} {
		t.Run(name, func(t *testing.T) {
			database := locktest.NewSource()
			var first, second atomic.Int32
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runLeading(ctx, service.NewLeadership(database.Lock(key)), time.Millisecond, func(context.Context) { first.Add(1) })
			runLeading(ctx, service.NewLeadership(database.Lock(key)), time.Millisecond, func(context.Context) { second.Add(1) })

			deadline := time.Now().Add(5 * time.Second)
			for first.Load()+second.Load() < 3 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if first.Load() > 0 && second.Load() > 0 {
				t.Fatalf("both replicas swept: %d and %d passes", first.Load(), second.Load())
			}
			if first.Load()+second.Load() < 3 {
				t.Fatalf("the leader swept %d times, want repeated passes", first.Load()+second.Load())
			}
		})
	}
}

func TestSitesSweepsUseDistinctLocks(t *testing.T) {
	if previewSweepLockID == hostnameSweepLockID {
		t.Fatal("the preview and hostname sweeps share one advisory key: only one of them would ever run")
	}
}
