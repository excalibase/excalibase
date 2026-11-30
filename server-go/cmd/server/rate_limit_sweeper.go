package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// rateLimitSweepLockID elects the one replica that deletes expired rate-limit windows.
const rateLimitSweepLockID int64 = 0x7261_7465_6c6d_0906

// rateLimitSweepInterval is how often the leader deletes windows that have ended. Expired
// rows are ignored by the counter, so this only bounds table size.
const rateLimitSweepInterval = 5 * time.Minute

type rateLimitSweepable interface {
	Sweep(ctx context.Context) (int64, error)
}

type leaderChecker interface {
	IsLeader(ctx context.Context) (bool, error)
}

// startRateLimitSweeper deletes expired rate-limit windows on the leading replica only. It
// returns the function that stops it.
func startRateLimitSweeper(ctx context.Context, counter rateLimitSweepable, leader leaderChecker, every time.Duration) func() {
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				sweepRateLimitsOnce(loopCtx, counter, leader)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func sweepRateLimitsOnce(ctx context.Context, counter rateLimitSweepable, leader leaderChecker) {
	leads, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("WARN: rate limit sweep: leadership unknown: %v", err)
		return
	}
	if !leads {
		return
	}
	if _, err := counter.Sweep(ctx); err != nil {
		log.Printf("WARN: rate limit sweep: %v", err)
	}
}

// startRateLimitCleanup wires the sweep to the platform's leader lock.
func startRateLimitCleanup(sqlStore storage.PlatformStore, counter rateLimitSweepable) func() {
	leadership := service.NewLeadership(leaderLock(sqlStore, rateLimitSweepLockID))
	stop := startRateLimitSweeper(context.Background(), counter, leadership, rateLimitSweepInterval)
	return func() {
		stop()
		if err := leadership.Close(context.Background()); err != nil {
			log.Printf("WARN: rate limit sweep: release leadership: %v", err)
		}
	}
}
