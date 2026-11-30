//go:build integration

package ratelimit_test

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

func sharedDB(t *testing.T) *sql.DB {
	t.Helper()
	return pgstore.New(t).DB()
}

func TestPostgresTwoReplicasShareOneBudget(t *testing.T) {
	db := sharedDB(t)
	replicaA := ratelimit.NewLimiter(ratelimit.NewPostgres(db), "login", 5, time.Minute)
	replicaB := ratelimit.NewLimiter(ratelimit.NewPostgres(db), "login", 5, time.Minute)
	ctx := context.Background()
	allowed := 0
	for i := 0; i < 10; i++ {
		replica := replicaA
		if i%2 == 1 {
			replica = replicaB
		}
		ok, err := replica.Allow(ctx, "user:1@10.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			allowed++
		}
	}
	if allowed != 5 {
		t.Fatalf("5 attempts across 2 replicas, got %d", allowed)
	}
}

func TestPostgresConcurrentHitsFromTwoReplicasNeverPassTheLimit(t *testing.T) {
	db := sharedDB(t)
	counters := []*ratelimit.Postgres{ratelimit.NewPostgres(db), ratelimit.NewPostgres(db)}
	var allowed atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 80; i++ {
		wg.Add(1)
		go func(counter *ratelimit.Postgres) {
			defer wg.Done()
			res, err := counter.Take(context.Background(), "k", 7, time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			if res.Allowed {
				allowed.Add(1)
			}
		}(counters[i%2])
	}
	wg.Wait()
	if allowed.Load() != 7 {
		t.Fatalf("allowed %d, want 7", allowed.Load())
	}
}

func TestPostgresRefusedHitsAreNotCountedAndRefundGivesOneBack(t *testing.T) {
	counter := ratelimit.NewPostgres(sharedDB(t))
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		counter.Take(ctx, "k", 2, time.Minute)
	}
	if err := counter.Refund(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	if res, _ := counter.Take(ctx, "k", 2, time.Minute); !res.Allowed || res.Hits != 2 {
		t.Fatalf("refused hits must not count, one refund frees exactly one: %+v", res)
	}
	if res, _ := counter.Take(ctx, "k", 2, time.Minute); res.Allowed {
		t.Fatal("budget is spent again")
	}
}

func TestPostgresWindowEndsOnTheDatabaseClock(t *testing.T) {
	counter := ratelimit.NewPostgres(sharedDB(t))
	ctx := context.Background()
	counter.Take(ctx, "k", 1, 300*time.Millisecond)
	if res, _ := counter.Take(ctx, "k", 1, 300*time.Millisecond); res.Allowed {
		t.Fatal("inside the window")
	}
	time.Sleep(400 * time.Millisecond)
	if res, _ := counter.Take(ctx, "k", 1, 300*time.Millisecond); !res.Allowed || res.Hits != 1 {
		t.Fatalf("a new window starts at 1: %+v", res)
	}
}

func TestPostgresClearAndSweep(t *testing.T) {
	counter := ratelimit.NewPostgres(sharedDB(t))
	ctx := context.Background()
	counter.Take(ctx, "a", 1, time.Minute)
	counter.Take(ctx, "b", 1, time.Minute)
	counter.Take(ctx, "dead", 1, 100*time.Millisecond)
	if err := counter.Clear(ctx, "a", "never-there"); err != nil {
		t.Fatal(err)
	}
	if res, _ := counter.Take(ctx, "a", 1, time.Minute); !res.Allowed {
		t.Fatal("a cleared key starts over")
	}
	time.Sleep(200 * time.Millisecond)
	removed, err := counter.Sweep(ctx)
	if err != nil || removed != 1 {
		t.Fatalf("sweep removed %d, %v; only the ended window goes", removed, err)
	}
	if res, _ := counter.Take(ctx, "b", 1, time.Minute); res.Allowed {
		t.Fatal("a live window survives the sweep")
	}
}

func TestPostgresFailsClosedWhenTheDatabaseIsGone(t *testing.T) {
	db := sharedDB(t)
	limiter := ratelimit.NewLimiter(ratelimit.NewPostgres(db), "login", 5, time.Minute)
	db.Close()
	ok, err := limiter.Allow(context.Background(), "k")
	if ok || err == nil {
		t.Fatalf("with no database the limiter must refuse and report: %v, %v", ok, err)
	}
}

// The hot path is one statement, so a hit should cost about what an empty query does. The
// numbers go to the log for the PR; a loose bound still catches a second round trip creeping in.
func TestPostgresTakeCostsAboutOneRoundTrip(t *testing.T) {
	db := sharedDB(t)
	counter := ratelimit.NewPostgres(db)
	ctx := context.Background()
	const runs = 300
	timed := func(run func(i int)) time.Duration {
		start := time.Now()
		for i := 0; i < runs; i++ {
			run(i)
		}
		return time.Since(start) / runs
	}
	baseline := timed(func(int) {
		var one int
		_ = db.QueryRowContext(ctx, "SELECT 1").Scan(&one)
	})
	allowed := timed(func(i int) { _, _ = counter.Take(ctx, "k-"+string(rune('a'+i%26))+time.Now().String(), 5, time.Hour) })
	refused := timed(func(int) { _, _ = counter.Take(ctx, "same", 1, time.Hour) })
	t.Logf("SELECT 1: %s, take (new key): %s, take (refused): %s", baseline, allowed, refused)
	if allowed > 10*baseline+time.Millisecond || refused > 10*baseline+time.Millisecond {
		t.Fatalf("take is far above one round trip: baseline %s, allowed %s, refused %s", baseline, allowed, refused)
	}
}
