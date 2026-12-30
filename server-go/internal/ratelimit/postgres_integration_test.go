//go:build integration

package ratelimit_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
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
	var last ratelimit.Result
	for i := 0; i < 3; i++ {
		last, _ = counter.Take(ctx, "k", 2, time.Minute)
	}
	if last.Allowed || last.WindowStart.IsZero() || last.Hits != 2 {
		t.Fatalf("a refusal reports the window that refused it: %+v", last)
	}
	if err := counter.Refund(ctx, "k", last.WindowStart); err != nil {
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

// A refund names the window its hit was counted in; it must not free a hit of a later window.
func TestPostgresRefundIgnoresAHitFromAnEarlierWindow(t *testing.T) {
	counter := ratelimit.NewPostgres(sharedDB(t))
	ctx := context.Background()
	old, _ := counter.Take(ctx, "k", 2, 200*time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	counter.Take(ctx, "k", 2, time.Minute)
	if err := counter.Refund(ctx, "k", old.WindowStart); err != nil {
		t.Fatal(err)
	}
	counter.Take(ctx, "k", 2, time.Minute)
	if res, _ := counter.Take(ctx, "k", 2, time.Minute); res.Allowed {
		t.Fatal("a refund for the old window freed a hit in the new one")
	}
}

// A key past the btree entry limit must count like any other: it is hashed before it is stored.
func TestPostgresCountsAKeyTooLongForAnIndex(t *testing.T) {
	counter := ratelimit.NewPostgres(sharedDB(t))
	ctx := context.Background()
	long := "typed-name-" + incompressible(4000)
	first, err := counter.Take(ctx, long, 1, time.Minute)
	if err != nil || !first.Allowed {
		t.Fatalf("%+v %v", first, err)
	}
	if second, _ := counter.Take(ctx, long, 1, time.Minute); second.Allowed {
		t.Fatal("the long key must be limited like a short one")
	}
	if err := counter.Clear(ctx, long); err != nil {
		t.Fatal(err)
	}
	if again, _ := counter.Take(ctx, long, 1, time.Minute); !again.Allowed {
		t.Fatal("a cleared long key starts over")
	}
	if other, _ := counter.Take(ctx, long+"y", 1, time.Minute); !other.Allowed {
		t.Fatal("keys that differ at the end share a budget")
	}
}

// The sweep deletes in bounded batches and gets through a backlog larger than one batch.
func TestPostgresSweepClearsABacklogInBatches(t *testing.T) {
	store := pgstore.New(t)
	db := store.DB()
	if _, err := db.Exec(`INSERT INTO shared_rate_limits (key, hits, window_start, expires_at)
		SELECT 'dead-' || g, 1, now() - interval '2 hours', now() - interval '1 hour' FROM generate_series(1, 2500) g`); err != nil {
		t.Fatal(err)
	}
	counter := ratelimit.NewPostgres(db)
	counter.Take(context.Background(), "live", 1, time.Hour)
	removed, err := counter.Sweep(context.Background())
	if err != nil || removed != 2500 {
		t.Fatalf("removed %d, %v; want the whole backlog of 2500", removed, err)
	}
	var left int
	if err := db.QueryRow(`SELECT count(*) FROM shared_rate_limits`).Scan(&left); err != nil || left != 1 {
		t.Fatalf("left %d, %v; the live window must stay", left, err)
	}
}

// The sweep must find ended windows through the expires_at index, not by reading the table.
func TestPostgresSweepUsesTheExpiryIndex(t *testing.T) {
	db := sharedDB(t)
	if _, err := db.Exec(`INSERT INTO shared_rate_limits (key, hits, window_start, expires_at)
		SELECT 'k-' || g, 1, now(), now() + interval '1 hour' FROM generate_series(1, 20000) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ANALYZE shared_rate_limits`); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`EXPLAIN SELECT key FROM shared_rate_limits WHERE expires_at <= now() ORDER BY expires_at LIMIT 1000`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		_ = rows.Scan(&line)
		plan.WriteString(line + "\n")
	}
	if !strings.Contains(plan.String(), "shared_rate_limits_expires_at_idx") {
		t.Fatalf("the sweep does not use the expiry index:\n%s", plan.String())
	}
}

// incompressible is n characters Postgres cannot shrink, so the key really is as long as it looks.
func incompressible(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		sum := sha256.Sum256([]byte(strconv.Itoa(i)))
		b.WriteString(hex.EncodeToString(sum[:]))
	}
	return b.String()[:n]
}

// Concurrent first hits on a brand-new key race on the insert: none may error, and exactly the limit is allowed.
func TestPostgresConcurrentFirstHitsOnNewKeysNeverErrorAndNeverExceedTheLimit(t *testing.T) {
	db := sharedDB(t)
	for _, limit := range []int{1, 5} {
		for round := 0; round < 25; round++ {
			key := fmt.Sprintf("fresh-%d-%d", limit, round)
			counters := []*ratelimit.Postgres{ratelimit.NewPostgres(db), ratelimit.NewPostgres(db)}
			var allowed, failed atomic.Int64
			var wg sync.WaitGroup
			for i := 0; i < 40; i++ {
				wg.Add(1)
				go func(counter *ratelimit.Postgres) {
					defer wg.Done()
					res, err := counter.Take(context.Background(), key, limit, time.Minute)
					switch {
					case err != nil:
						failed.Add(1)
					case res.Allowed:
						allowed.Add(1)
					}
				}(counters[i%2])
			}
			wg.Wait()
			if failed.Load() != 0 || allowed.Load() != int64(limit) {
				t.Fatalf("limit %d round %d: %d errors, %d allowed", limit, round, failed.Load(), allowed.Load())
			}
		}
	}
}

func TestPostgresPeekReadsWithoutCounting(t *testing.T) {
	counter := ratelimit.NewPostgres(sharedDB(t))
	ctx := context.Background()
	const key = "peek|office"
	if res, err := counter.Peek(ctx, key, 1, time.Minute); err != nil || !res.Allowed {
		t.Fatalf("no window yet: %+v %v", res, err)
	}
	if res, err := counter.Take(ctx, key, 1, time.Minute); err != nil || !res.Allowed {
		t.Fatalf("peeking spent the budget: %+v %v", res, err)
	}
	if res, err := counter.Peek(ctx, key, 1, time.Minute); err != nil || res.Allowed || res.Hits != 1 {
		t.Fatalf("spent: %+v %v", res, err)
	}
}

// An address is free again when its window ends, not only when the sweep has
// deleted the row (EXC-1419).
func TestPostgresPeekAllowsAgainWhenTheWindowHasEnded(t *testing.T) {
	counter := ratelimit.NewPostgres(sharedDB(t))
	ctx := context.Background()
	const key, window = "peek|window-over", 500 * time.Millisecond
	if _, err := counter.Take(ctx, key, 1, window); err != nil {
		t.Fatal(err)
	}
	if res, err := counter.Peek(ctx, key, 1, window); err != nil || res.Allowed {
		t.Fatalf("inside the window: %+v %v", res, err)
	}
	time.Sleep(window + 100*time.Millisecond)
	if res, err := counter.Peek(ctx, key, 1, window); err != nil || !res.Allowed {
		t.Fatalf("after the window: %+v %v", res, err)
	}
}
