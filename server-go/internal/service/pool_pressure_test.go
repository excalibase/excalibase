package service

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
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

// heartbeats is the shared table of when each replica last checked in.
type heartbeats struct {
	mu      sync.Mutex
	clock   *poolClock
	seen    map[string]time.Time
	err     error
	beatErr error
}

func newHeartbeats(clock *poolClock) *heartbeats {
	return &heartbeats{clock: clock, seen: map[string]time.Time{}}
}

func (h *heartbeats) Beat(_ context.Context, replica string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.beatErr != nil {
		return h.beatErr
	}
	h.seen[replica] = h.clock.now()
	return nil
}

func (h *heartbeats) Ages(context.Context) (map[string]time.Duration, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return nil, h.err
	}
	ages := map[string]time.Duration{}
	for replica, at := range h.seen {
		ages[replica] = h.clock.now().Sub(at)
	}
	return ages, nil
}

type poolFleet struct {
	alerts *AlertingService
	clock  *poolClock
	beats  *heartbeats
}

func newPoolFleet(t *testing.T) *poolFleet {
	t.Helper()
	clock := &poolClock{at: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
	return &poolFleet{alerts: NewAlertingService(t.TempDir()), clock: clock, beats: newHeartbeats(clock)}
}

func (f *poolFleet) replica(name string, inUse *int, lock storage.LeaderLock) *PoolPressureMonitor {
	monitor := NewPoolPressureMonitor(func() sql.DBStats {
		return sql.DBStats{MaxOpenConnections: 20, InUse: *inUse}
	}, f.alerts, f.clock.now)
	monitor.SetReplica(name)
	monitor.SetHeartbeats(f.beats)
	if lock != nil {
		monitor.SetLeadership(NewLeadership(lock))
	}
	return monitor
}

// pin raises the alert: the pool at its ceiling for the whole window.
func (f *poolFleet) pin(m *PoolPressureMonitor) {
	m.Beat(context.Background())
	m.Sample(context.Background())
	f.clock.at = f.clock.at.Add(poolFullFor)
	m.Beat(context.Background())
	m.Sample(context.Background())
}

// A pod that raised the alert is gone (pods often restart right after the pool
// is exhausted), so nothing would ever resolve its replica-keyed alert. The
// leading replica does, once the pod's heartbeat stops.
func TestPoolPressure_TheLeaderResolvesTheAlertOfAReplicaWhoseHeartbeatStopped(t *testing.T) {
	fleet := newPoolFleet(t)
	full, idle := 20, 0
	gone := fleet.replica("pod-gone", &full, nil)
	leader := fleet.replica("pod-leader", &idle, AlwaysLeader{})
	notifier := &recordingNotifier{}
	leader.SetNotifier(notifier)
	fleet.pin(gone)

	fleet.clock.at = fleet.clock.at.Add(poolHeartbeatStaleAfter - time.Second)
	leader.Beat(context.Background())
	leader.SweepStale(context.Background())
	if poolAlertsOpen(fleet.alerts) != 1 {
		t.Fatal("a replica that checked in a moment ago lost its alert")
	}
	fleet.clock.at = fleet.clock.at.Add(2 * time.Second)
	leader.Beat(context.Background())
	leader.SweepStale(context.Background())
	if poolAlertsOpen(fleet.alerts) != 0 || notifier.resolved != 1 {
		t.Fatalf("open=%d resolved=%d, want the vanished replica's alert resolved once", poolAlertsOpen(fleet.alerts), notifier.resolved)
	}
}

// The replica whose pool is exhausted cannot write to the alert table, but its
// heartbeat goes through a connection of its own: the alert must stay.
func TestPoolPressure_AStarvedReplicaThatStillChecksInKeepsItsAlert(t *testing.T) {
	fleet := newPoolFleet(t)
	full, idle := 20, 0
	starved := fleet.replica("pod-starved", &full, nil)
	leader := fleet.replica("pod-leader", &idle, AlwaysLeader{})
	notifier := &recordingNotifier{}
	leader.SetNotifier(notifier)
	fleet.pin(starved)

	for elapsed := time.Duration(0); elapsed <= 2*poolLegacyGrace; elapsed += poolSampleEvery {
		fleet.clock.at = fleet.clock.at.Add(poolSampleEvery)
		starved.Beat(context.Background()) // its Sample is stuck waiting for a connection
		leader.Beat(context.Background())
		leader.SweepStale(context.Background())
	}
	if poolAlertsOpen(fleet.alerts) != 1 || notifier.resolved != 0 {
		t.Fatalf("open=%d resolved=%d, want the starved replica's alert kept", poolAlertsOpen(fleet.alerts), notifier.resolved)
	}
}

func TestPoolPressure_TheAlertKeepsTheTimeItWasRaised(t *testing.T) {
	fleet := newPoolFleet(t)
	full := 20
	pinned := fleet.replica("pod-a", &full, nil)
	fleet.pin(pinned)
	raisedAt := fleet.clock.at
	for range 5 {
		fleet.clock.at = fleet.clock.at.Add(poolSampleEvery)
		pinned.Beat(context.Background())
		pinned.Sample(context.Background())
	}
	for _, alert := range fleet.alerts.GetActiveAlerts() {
		if alert.Timestamp == nil || !alert.Timestamp.Time.Equal(raisedAt) {
			t.Fatalf("alert time moved to %v, want the raise time %v", alert.Timestamp, raisedAt)
		}
	}
}

func TestPoolPressure_OnlyTheLeaderSweeps(t *testing.T) {
	fleet := newPoolFleet(t)
	full, idle := 20, 0
	gone := fleet.replica("pod-gone", &full, nil)
	follower := fleet.replica("pod-follower", &idle, &refusingLock{})
	fleet.pin(gone)

	fleet.clock.at = fleet.clock.at.Add(poolHeartbeatStaleAfter + time.Second)
	follower.Beat(context.Background())
	follower.SweepStale(context.Background())
	if poolAlertsOpen(fleet.alerts) != 1 {
		t.Fatal("a follower resolved an alert")
	}
}

// With the heartbeats unreadable nobody can say a replica is gone.
func TestPoolPressure_UnreadableHeartbeatsResolveNothing(t *testing.T) {
	fleet := newPoolFleet(t)
	full, idle := 20, 0
	gone := fleet.replica("pod-gone", &full, nil)
	leader := fleet.replica("pod-leader", &idle, AlwaysLeader{})
	fleet.pin(gone)

	fleet.clock.at = fleet.clock.at.Add(time.Hour)
	fleet.beats.err = errors.New("platform database down")
	leader.SweepStale(context.Background())
	if poolAlertsOpen(fleet.alerts) != 1 {
		t.Fatal("an alert was resolved without knowing the replica was gone")
	}
}

// The alert from before alerts were per replica has no replica to ask; the
// leader resolves it once it has been open longer than a rollout takes.
func TestPoolPressure_TheLeaderResolvesTheOldUnkeyedAlertAfterARollout(t *testing.T) {
	fleet := newPoolFleet(t)
	full, idle := 20, 0
	legacy := NewPoolPressureMonitor(func() sql.DBStats { return sql.DBStats{MaxOpenConnections: 20, InUse: full} }, fleet.alerts, fleet.clock.now)
	legacy.Sample(context.Background())
	fleet.clock.at = fleet.clock.at.Add(poolFullFor)
	legacy.Sample(context.Background())
	leader := fleet.replica("pod-leader", &idle, AlwaysLeader{})
	leader.Beat(context.Background())

	leader.SweepStale(context.Background())
	if poolAlertsOpen(fleet.alerts) != 1 {
		t.Fatal("the old alert was resolved while an old pod may still be raising it")
	}
	fleet.clock.at = fleet.clock.at.Add(poolLegacyGrace + time.Second)
	leader.Beat(context.Background())
	leader.SweepStale(context.Background())
	if poolAlertsOpen(fleet.alerts) != 0 {
		t.Fatal("the old unkeyed alert was never resolved")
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

// A replica with no heartbeat row at all (never wrote one, or the row was
// cleaned up) is as gone as one whose row is old.
func TestPoolPressure_AReplicaWithNoHeartbeatRowHasNoClaimOnItsAlert(t *testing.T) {
	fleet := newPoolFleet(t)
	full, idle := 20, 0
	unseen := fleet.replica("pod-unseen", &full, nil)
	leader := fleet.replica("pod-leader", &idle, AlwaysLeader{})
	unseen.Sample(context.Background())
	fleet.clock.at = fleet.clock.at.Add(poolFullFor)
	unseen.Sample(context.Background())

	leader.Beat(context.Background())
	leader.SweepStale(context.Background())
	if poolAlertsOpen(fleet.alerts) != 0 {
		t.Fatal("an alert with no replica heartbeat was kept")
	}
}

func (h *heartbeats) fail(err error) { h.beatErr = err }

// A heartbeat that cannot be written is logged and the monitor carries on.
func TestPoolPressure_ABeatThatFailsDoesNotStopTheMonitor(t *testing.T) {
	fleet := newPoolFleet(t)
	full := 20
	monitor := fleet.replica("pod-a", &full, nil)
	fleet.beats.fail(errors.New("probe connection down"))
	monitor.Beat(context.Background())
	if _, beat := fleet.beats.seen["pod-a"]; beat {
		t.Fatal("the failing store recorded a beat")
	}
}

// Run beats at once and on every tick, samples, and sweeps as the leader; it
// ends with its context.
func TestPoolPressure_RunBeatsSamplesAndSweepsUntilItsContextEnds(t *testing.T) {
	fleet := newPoolFleet(t)
	full, idle := 20, 0
	gone := fleet.replica("pod-gone", &full, nil)
	fleet.pin(gone)
	fleet.clock.at = fleet.clock.at.Add(poolHeartbeatStaleAfter + time.Second)
	leader := fleet.replica("pod-leader", &idle, AlwaysLeader{})
	leader.every = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		leader.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for poolAlertsOpen(fleet.alerts) != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if poolAlertsOpen(fleet.alerts) != 0 {
		t.Fatal("Run never swept the vanished replica's alert")
	}
}
