package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

type fakeAges struct {
	ages map[string]time.Duration
	err  error
}

func (f *fakeAges) Ages(context.Context) (map[string]time.Duration, error) { return f.ages, f.err }

func newTestWatch(t *testing.T, configured int, ages *fakeAges) *replicaWatch {
	t.Helper()
	t.Cleanup(func() { orgguard.SetLiveReplicas(0) })
	now := time.Unix(1000, 0)
	return &replicaWatch{configured: configured, ages: ages, now: func() time.Time { return now }}
}

// EXC-916 review: kubectl scale or an autoscaler can run more pods than
// PROVISIONING_REPLICAS says; the heartbeats show how many are alive.
func TestReplicaWatchCountsThePodsAlive(t *testing.T) {
	ages := &fakeAges{ages: map[string]time.Duration{"a": time.Second, "b": 30 * time.Second, "gone": 10 * time.Minute}}
	watch := newTestWatch(t, 1, ages)
	if watch.many() {
		t.Fatal("before the first count one configured replica is many")
	}
	watch.check(context.Background())
	if !watch.many() {
		t.Fatal("two pods alive with one configured: still checks as one replica")
	}
	ages.ages = map[string]time.Duration{"a": time.Second, "b": 10 * time.Minute}
	watch.check(context.Background())
	if watch.many() {
		t.Fatal("one pod alive again: still checks as many")
	}
}

// An unreadable heartbeat table keeps what the last count said.
func TestReplicaWatchKeepsTheLastCountWhenUnreadable(t *testing.T) {
	ages := &fakeAges{ages: map[string]time.Duration{"a": time.Second, "b": time.Second}}
	watch := newTestWatch(t, 1, ages)
	watch.check(context.Background())
	ages.err = errors.New("db down")
	watch.check(context.Background())
	if !watch.many() {
		t.Fatal("an unreadable count dropped back to one replica")
	}
}

// The suspension guards follow the live count, whatever they were configured with.
func TestReplicaWatchMakesEveryGuardCheckAsMany(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Items["p1"] = &domain.DatabaseInstance{ProjectID: "p1", OrgID: "o1", Status: string(domain.StatusActive)}
	suspended := false
	now := time.Unix(1000, 0)
	guard := orgguard.New(instances, func(context.Context) (map[string]bool, error) {
		return map[string]bool{"o1": suspended}, nil
	}).WithClock(func() time.Time { return now }).WithReplicas(1)
	watch := newTestWatch(t, 1, &fakeAges{ages: map[string]time.Duration{"a": time.Second, "b": time.Second}})
	watch.check(context.Background())
	_ = guard.CheckServing(context.Background(), "p1")
	suspended = true
	now = now.Add(time.Second)
	if err := guard.CheckServing(context.Background(), "p1"); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("two pods alive, one configured: %v a second after a suspension, want refused", err)
	}
}

// The stopped-project sweep runs while more pods are alive than configured.
func TestStoppedProjectSweepFollowsTheLiveCount(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Items["paused"] = &domain.DatabaseInstance{ProjectID: "paused", Status: string(domain.StatusPaused)}
	holder := &fakeHolder{held: []string{"paused"}, told: map[string]string{}}
	many := false
	sweep := stoppedProjectSweep(config.AppConfig{ProvisioningReplicas: 1}, func() bool { return many }, instances, holder)
	sweep(context.Background())
	if len(holder.told) != 0 {
		t.Fatalf("one pod alive: swept %v", holder.told)
	}
	many = true
	sweep(context.Background())
	if holder.told["paused"] != string(domain.StatusPaused) {
		t.Fatalf("two pods alive: told %v", holder.told)
	}
}

// A rollout's extra pod comes and goes; only more pods than configured for
// minutes is worth an alert.
func TestReplicaWatchAlertsOnlyWhenTheExtraPodsStay(t *testing.T) {
	ages := &fakeAges{ages: map[string]time.Duration{"a": time.Second, "b": time.Second}}
	now := time.Unix(1000, 0)
	watch := newTestWatch(t, 1, ages)
	watch.now = func() time.Time { return now }
	watch.check(context.Background())
	now = now.Add(replicaAlertAfter - time.Second)
	watch.check(context.Background())
	if watch.alerted {
		t.Fatal("alerted inside a rollout's window")
	}
	now = now.Add(time.Second)
	watch.check(context.Background())
	if !watch.alerted {
		t.Fatal("no alert after the extra pod stayed")
	}
	ages.ages = map[string]time.Duration{"a": time.Second}
	watch.check(context.Background())
	if watch.alerted || !watch.overSince.IsZero() {
		t.Fatal("the alert outlived the extra pod")
	}
}
