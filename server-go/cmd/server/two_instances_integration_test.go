//go:build integration

package main

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/creditmeter"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// twoInstances is two provisioning pods on one platform database: each has its
// own store (so its own pools and its own leader session) and its own router.
type twoInstances struct {
	a, b *pgWorld
	url  string
}

func newTwoInstances(t *testing.T) *twoInstances {
	t.Helper()
	silenceRecovererStacks(t)
	first, url := pgstore.NewWithURL(t)
	second, err := postgres.New(url) // a second pod booting against a migrated database
	if err != nil {
		t.Fatalf("second instance: %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })
	build := func(store *postgres.Store) *pgWorld {
		world := &pgWorld{t: t, store: store, persons: map[string]*pgPerson{}}
		world.router = buildRouter(config.AppConfig{DeploymentMode: "cloud", AppHostingEnabled: true}, store, store, world.deps())
		return world
	}
	return &twoInstances{a: build(first), b: build(second), url: url}
}

// Every background loop is guarded by one advisory key; a key that both pods
// could hold would run its loop twice (a double sweep, a double meter, a double mail).
func TestTwoInstances_EveryLeaderKeyHasExactlyOneOwner(t *testing.T) {
	pods := newTwoInstances(t)
	keys := advisoryKeyDeclarations(t)
	if len(keys) < 25 {
		t.Fatalf("found %d keys: the scan is not reading them", len(keys))
	}
	ctx := context.Background()
	for _, key := range keys {
		value, err := strconv.ParseInt(strings.ReplaceAll(key.literal, "_", ""), 0, 64)
		if err != nil {
			t.Fatalf("%s: %v", key.name, err)
		}
		var wg sync.WaitGroup
		won := make([]bool, 2)
		for i, world := range []*pgWorld{pods.a, pods.b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				lease, got, err := leaderLock(world.store, value).Acquire(ctx)
				if err != nil {
					t.Errorf("%s: pod %d: %v", key.name, i, err)
				}
				won[i] = got
				_ = lease
			}()
		}
		wg.Wait()
		if won[0] == won[1] {
			t.Errorf("%s: pod A leads %v, pod B leads %v, want exactly one", key.name, won[0], won[1])
		}
	}
}

// The credit meter's runner is the loop that bills: with two pods it samples
// and bills once per round, and when the leader stands down the other takes over.
func TestTwoInstances_TheCreditMeterRunsOnceAndFailsOver(t *testing.T) {
	pods := newTwoInstances(t)
	ctx := context.Background()
	var mu sync.Mutex
	rounds := map[string]int{}
	pod := func(name string, world *pgWorld) (*creditmeter.Runner, *service.Leadership) {
		leadership := service.NewLeadership(leaderLock(world.store, creditMeterLockID))
		count := func(kind string) func(context.Context) error {
			return func(context.Context) error {
				mu.Lock()
				defer mu.Unlock()
				rounds[name+" "+kind]++
				return nil
			}
		}
		return creditmeter.NewRunner(leadership, count("sample"), count("bill")), leadership
	}
	runnerA, leadA := pod("A", pods.a)
	runnerB, _ := pod("B", pods.b)
	for round := 0; round < 10; round++ {
		runnerA.Tick(ctx)
		runnerB.Tick(ctx)
	}
	if rounds["A sample"]+rounds["B sample"] != 10 || rounds["A bill"]+rounds["B bill"] != 10 {
		t.Fatalf("10 rounds on two pods sampled %v: want each round once, billed once", rounds)
	}
	if rounds["B sample"] != 0 {
		t.Fatalf("pod B ran %d rounds while pod A led", rounds["B sample"])
	}
	if err := leadA.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 5; round++ {
		runnerA.Tick(ctx) // A re-takes the lock only if B did not
		runnerB.Tick(ctx)
	}
	if total := rounds["A sample"] + rounds["B sample"]; total != 15 {
		t.Fatalf("after the leader stood down, 5 more rounds gave %d in total, want 15: %v", total, rounds)
	}
}

// Both pods answer, over the one database: what one writes the other reads, and a
// session one issued is good on the other.
func TestTwoInstances_HTTPWorksOnBoth(t *testing.T) {
	pods := newTwoInstances(t)
	owner := pods.a.signUp("twopods")
	for _, world := range []*pgWorld{pods.a, pods.b} {
		if code, body := world.call(owner.session, http.MethodGet, "/api/orgs/", ""); code != http.StatusOK {
			t.Fatalf("listing orgs on a pod: %d %s", code, body)
		}
	}
	org := pods.a.createOrg(owner, "two-pods-org")
	projectOnB := pods.b.project(owner, org, "madeonb")
	for name, world := range map[string]*pgWorld{"A": pods.a, "B": pods.b} {
		if code, body := world.call(owner.session, http.MethodGet, "/api/projects/"+projectOnB.container+"/services", ""); code != http.StatusOK {
			t.Errorf("pod %s reading the project pod B made: %d %s", name, code, body)
		}
	}
	if session := pods.b.login("twopods", testutil.FixturePassword("twopods")); session == "" {
		t.Error("pod B refused a login for a person pod A made")
	}
}
