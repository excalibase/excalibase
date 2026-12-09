package main

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeLeader struct {
	leads bool
	err   error
}

func (f fakeLeader) IsLeader(context.Context) (bool, error) { return f.leads, f.err }

type fakeSweepable struct{ sweeps atomic.Int32 }

func (f *fakeSweepable) Sweep(context.Context) (int64, error) {
	f.sweeps.Add(1)
	return 1, nil
}

func TestOnlyTheLeaderSweepsExpiredRateLimits(t *testing.T) {
	cases := map[string]struct {
		leader fakeLeader
		want   int32
	}{
		"leader":         {fakeLeader{leads: true}, 1},
		"follower":       {fakeLeader{}, 0},
		"unknown leader": {fakeLeader{err: errors.New("lock down")}, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			counter := &fakeSweepable{}
			sweepRateLimitsOnce(context.Background(), counter, tc.leader)
			if got := counter.sweeps.Load(); got != tc.want {
				t.Fatalf("sweeps = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestRateLimitSweeperRunsOnATickAndStops(t *testing.T) {
	counter := &fakeSweepable{}
	stop := startRateLimitSweeper(context.Background(), counter, fakeLeader{leads: true}, 5*time.Millisecond)
	deadline := time.After(2 * time.Second)
	for counter.sweeps.Load() < 2 {
		select {
		case <-deadline:
			t.Fatal("the sweeper never ticked")
		case <-time.After(time.Millisecond):
		}
	}
	stop()
	after := counter.sweeps.Load()
	time.Sleep(30 * time.Millisecond)
	if counter.sweeps.Load() != after {
		t.Fatal("the sweeper kept running after stop")
	}
}

// Counting in process hands every replica its own copy of the limit. The constructors
// default to it for tests; production code must only reach it through those defaults.
func TestNoProductionCodeCountsLimitsInProcessOutsideTheTestDefaults(t *testing.T) {
	allowed := map[string]bool{
		"../../internal/handler/auth.go":           true,
		"../../internal/handler/email_tokens.go":   true,
		"../../internal/handler/email_verifier.go": true,
		// The S3 gateway has no database by design (ADR 0044); its failure budgets are per replica.
		"../../cmd/s3gateway/main.go": true,
	}
	for path, file := range productionFiles(t) {
		if strings.HasPrefix(path, "../../internal/ratelimit/") || allowed[path] {
			continue
		}
		if usesIdent(file, "NewMemory") || usesIdent(file, "NewMemoryWithClock") {
			t.Errorf("%s counts limits in process; production limits count in Postgres", path)
		}
	}
}

// main must hand the shared counter to every handler that defaults to the in-process one.
func TestMainSharesTheRateCounterWithEveryDefaultingHandler(t *testing.T) {
	source, err := readWiringSource()
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []string{"authHandler.SetRateCounter(rateCounter)", "emailTokensHandler.SetRateCounter(rateCounter)", "emailVerifier.SetRateCounter(rateCounter)"} {
		if !strings.Contains(string(source), call) {
			t.Errorf("the wiring source no longer calls %s: that handler would count in process", call)
		}
	}
}
