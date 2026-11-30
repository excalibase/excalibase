//go:build integration

package loginguard_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/loginguard"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// Two replicas guarding one account share one budget of five: not five each.
var bg = context.Background()

const guessedIdentity = "user:u1@203.0.113.0"

func TestGuardBudgetHoldsAcrossTwoReplicasInPostgres(t *testing.T) {
	db := pgstore.New(t).DB()
	replicas := []*loginguard.Guard{
		loginguard.New(ratelimit.NewPostgres(db), 5, time.Minute),
		loginguard.New(ratelimit.NewPostgres(db), 5, time.Minute),
	}
	var allowed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(guard *loginguard.Guard) {
			defer wg.Done()
			res, err := guard.Attempt(bg, guessedIdentity)
			if err != nil {
				t.Error(err)
			}
			if res.Allowed {
				allowed.Add(1)
			}
		}(replicas[i%2])
	}
	wg.Wait()
	if allowed.Load() != 5 {
		t.Fatalf("allowed %d attempts across 2 replicas, want 5", allowed.Load())
	}
	if err := replicas[1].Succeeded(bg, guessedIdentity); err != nil {
		t.Fatal(err)
	}
	if res, _ := replicas[0].Attempt(bg, guessedIdentity); !res.Allowed {
		t.Fatal("a success on one replica clears the count for the other")
	}
}

func TestSlowdownCountsAcrossTwoReplicasInPostgres(t *testing.T) {
	db := pgstore.New(t).DB()
	slow := func() *loginguard.Slowdown {
		return loginguard.NewSlowdown(ratelimit.NewPostgres(db), 2, 100*time.Millisecond, time.Second, 6, time.Minute)
	}
	replicas := []*loginguard.Slowdown{slow(), slow()}
	var lastDelay time.Duration
	allowed := 0
	for i := 0; i < 10; i++ {
		delay, res, err := replicas[i%2].Begin(bg, "user:u1", true)
		if err != nil {
			t.Fatal(err)
		}
		if res.Allowed {
			allowed++
			lastDelay = delay
		}
	}
	if allowed != 6 || lastDelay != 300*time.Millisecond {
		t.Fatalf("allowed %d (want the hard cap of 6), last delay %s (want 300ms: 3 past the free 2)", allowed, lastDelay)
	}
}
