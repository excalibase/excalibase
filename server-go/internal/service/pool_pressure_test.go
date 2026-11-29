package service

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

type poolClock struct{ at time.Time }

func (c *poolClock) now() time.Time { return c.at }

type recordingNotifier struct{ raised, resolved int }

func (n *recordingNotifier) Notify(_ context.Context, change AlertChange) {
	if change.Raised != nil {
		n.raised++
	}
	if change.Resolved != nil {
		n.resolved++
	}
}

func poolMonitor(t *testing.T, inUse *int) (*PoolPressureMonitor, *poolClock, *recordingNotifier, *AlertingService) {
	t.Helper()
	alerts := NewAlertingService(t.TempDir())
	clock := &poolClock{at: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
	monitor := NewPoolPressureMonitor(func() sql.DBStats {
		return sql.DBStats{MaxOpenConnections: 20, InUse: *inUse}
	}, alerts, clock.now)
	notifier := &recordingNotifier{}
	monitor.SetNotifier(notifier)
	return monitor, clock, notifier, alerts
}

func openPoolAlerts(alerts *AlertingService) int {
	count := 0
	for _, alert := range alerts.GetActiveAlerts() {
		if alert.Metric == poolMetric && !alert.Resolved {
			count++
		}
	}
	return count
}

// A pool pinned at its ceiling for five minutes raises one alert; a pool that
// is merely busy for a moment raises nothing.
func TestPoolPressure_RaisesOnlyAfterFiveMinutesAtTheCeiling(t *testing.T) {
	inUse := 20
	monitor, clock, notifier, alerts := poolMonitor(t, &inUse)
	ctx := context.Background()

	monitor.Sample(ctx)
	clock.at = clock.at.Add(4 * time.Minute)
	monitor.Sample(ctx)
	if openPoolAlerts(alerts) != 0 || notifier.raised != 0 {
		t.Fatal("raised before five minutes at the ceiling")
	}
	clock.at = clock.at.Add(61 * time.Second)
	monitor.Sample(ctx)
	monitor.Sample(ctx)
	if openPoolAlerts(alerts) != 1 || notifier.raised != 1 {
		t.Fatalf("open=%d raised=%d, want one alert raised once", openPoolAlerts(alerts), notifier.raised)
	}
}

func TestPoolPressure_ADipBelowTheCeilingRestartsTheClock(t *testing.T) {
	inUse := 20
	monitor, clock, _, alerts := poolMonitor(t, &inUse)
	ctx := context.Background()
	monitor.Sample(ctx)
	clock.at = clock.at.Add(4 * time.Minute)
	inUse = 15
	monitor.Sample(ctx)
	inUse = 20
	clock.at = clock.at.Add(time.Minute)
	monitor.Sample(ctx)
	clock.at = clock.at.Add(4 * time.Minute)
	monitor.Sample(ctx)
	if openPoolAlerts(alerts) != 0 {
		t.Fatal("the five minutes were counted across a dip")
	}
}

func TestPoolPressure_ResolvesWhenThePoolDrops(t *testing.T) {
	inUse := 20
	monitor, clock, notifier, alerts := poolMonitor(t, &inUse)
	ctx := context.Background()
	monitor.Sample(ctx)
	clock.at = clock.at.Add(6 * time.Minute)
	monitor.Sample(ctx)
	inUse = 12
	clock.at = clock.at.Add(30 * time.Second)
	monitor.Sample(ctx)
	if openPoolAlerts(alerts) != 0 || notifier.resolved != 1 {
		t.Fatalf("open=%d resolved=%d, want the alert resolved", openPoolAlerts(alerts), notifier.resolved)
	}
}

func TestPoolPressure_UnboundedPoolNeverAlerts(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	clock := &poolClock{at: time.Now()}
	monitor := NewPoolPressureMonitor(func() sql.DBStats { return sql.DBStats{InUse: 99} }, alerts, clock.now)
	monitor.Sample(context.Background())
	clock.at = clock.at.Add(time.Hour)
	monitor.Sample(context.Background())
	if openPoolAlerts(alerts) != 0 {
		t.Fatal("an unbounded pool cannot be exhausted")
	}
}

// Two replicas share the alert table. One whose pool is full must not have its
// alert resolved by the other, whose pool is fine, on every sample.
func TestPoolPressure_AReplicaDoesNotResolveAnotherReplicasAlert(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	clock := &poolClock{at: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
	full, idle := 20, 0
	build := func(replica string, inUse *int) *PoolPressureMonitor {
		monitor := NewPoolPressureMonitor(func() sql.DBStats {
			return sql.DBStats{MaxOpenConnections: 20, InUse: *inUse}
		}, alerts, clock.now)
		monitor.SetReplica(replica)
		return monitor
	}
	pinned, healthy := build("pod-a", &full), build("pod-b", &idle)

	pinned.Sample(context.Background())
	clock.at = clock.at.Add(poolFullFor)
	pinned.Sample(context.Background())
	healthy.Sample(context.Background())

	open := 0
	for _, alert := range alerts.GetActiveAlerts() {
		if !alert.Resolved && strings.HasPrefix(alert.Metric, poolMetric) {
			open++
		}
	}
	if open != 1 {
		t.Fatalf("%d pool alerts open after the healthy replica sampled, want the pinned one's 1", open)
	}
}

// A pod that raised the alert is gone (pods often restart right after the pool
// is exhausted), so nothing would ever resolve its replica-keyed alert. The
// leading replica does, once the pod has not sampled for a while.
func TestPoolPressure_TheLeaderResolvesTheAlertOfAReplicaThatIsGone(t *testing.T) {
	for _, replica := range []string{"pod-gone", ""} { // "" is the key before alerts were per replica
		alerts := NewAlertingService(t.TempDir())
		clock := &poolClock{at: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
		full, idle := 20, 0
		gone := NewPoolPressureMonitor(func() sql.DBStats { return sql.DBStats{MaxOpenConnections: 20, InUse: full} }, alerts, clock.now)
		gone.SetReplica(replica)
		gone.Sample(context.Background())
		clock.at = clock.at.Add(poolFullFor)
		gone.Sample(context.Background())
		if openPoolAlerts(alerts) == 0 && replica == "" {
			// openPoolAlerts matches the legacy key only
			t.Fatal("setup: no alert raised")
		}

		leader := NewPoolPressureMonitor(func() sql.DBStats { return sql.DBStats{MaxOpenConnections: 20, InUse: idle} }, alerts, clock.now)
		leader.SetReplica("pod-leader")
		leader.SetLeadership(NewLeadership(AlwaysLeader{}))
		notifier := &recordingNotifier{}
		leader.SetNotifier(notifier)

		leader.SweepStale(context.Background())
		if poolAlertsOpen(alerts) != 1 {
			t.Fatalf("replica %q: a replica that sampled a moment ago lost its alert", replica)
		}
		clock.at = clock.at.Add(poolStaleAfter + time.Second)
		leader.SweepStale(context.Background())
		if poolAlertsOpen(alerts) != 0 || notifier.resolved != 1 {
			t.Fatalf("replica %q: open=%d resolved=%d, want the vanished replica's alert resolved", replica, poolAlertsOpen(alerts), notifier.resolved)
		}
	}
}

func TestPoolPressure_AReplicaStillSamplingKeepsItsAlertPastTheStaleAge(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	clock := &poolClock{at: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
	full := 20
	live := NewPoolPressureMonitor(func() sql.DBStats { return sql.DBStats{MaxOpenConnections: 20, InUse: full} }, alerts, clock.now)
	live.SetReplica("pod-live")
	live.SetLeadership(NewLeadership(AlwaysLeader{}))
	live.Sample(context.Background())
	for elapsed := time.Duration(0); elapsed <= poolStaleAfter+poolFullFor; elapsed += poolSampleEvery {
		clock.at = clock.at.Add(poolSampleEvery)
		live.Sample(context.Background())
		live.SweepStale(context.Background())
	}
	if poolAlertsOpen(alerts) != 1 {
		t.Fatalf("%d alerts open, want the live replica's alert kept", poolAlertsOpen(alerts))
	}
}

func TestPoolPressure_OnlyTheLeaderSweeps(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	clock := &poolClock{at: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
	full := 20
	gone := NewPoolPressureMonitor(func() sql.DBStats { return sql.DBStats{MaxOpenConnections: 20, InUse: full} }, alerts, clock.now)
	gone.SetReplica("pod-gone")
	gone.Sample(context.Background())
	clock.at = clock.at.Add(poolFullFor)
	gone.Sample(context.Background())

	clock.at = clock.at.Add(poolStaleAfter + time.Second)
	follower := NewPoolPressureMonitor(func() sql.DBStats { return sql.DBStats{MaxOpenConnections: 20} }, alerts, clock.now)
	follower.SetLeadership(NewLeadership(&refusingLock{}))
	follower.SweepStale(context.Background())
	if poolAlertsOpen(alerts) != 1 {
		t.Fatal("a follower resolved an alert")
	}
}

func poolAlertsOpen(alerts *AlertingService) int {
	open := 0
	for _, alert := range alerts.GetActiveAlerts() {
		if !alert.Resolved && strings.HasPrefix(alert.Metric, poolMetric) {
			open++
		}
	}
	return open
}
