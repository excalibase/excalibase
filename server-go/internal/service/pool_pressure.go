package service

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	poolMetric = "platform.db_pool"
	// poolFullFor is how long every connection must stay in use before the
	// pool counts as exhausted: bursts fill it for seconds without harm.
	poolFullFor = 5 * time.Minute
	// poolSampleEvery is how often the pool is read.
	poolSampleEvery = 30 * time.Second
	// poolHeartbeatStaleAfter is how long a replica may go without checking in
	// before its alert counts as orphaned. The heartbeat does not touch the main
	// pool, so a replica with a full pool still beats; this is a few beats.
	poolHeartbeatStaleAfter = 2 * time.Minute
	// poolLegacyGrace is how long the alert from before alerts were per replica
	// stays open: an old pod still running during a rollout re-raises it, and
	// resolving it each sample would mail a flap every 30 seconds.
	poolLegacyGrace = 10 * time.Minute
)

// PoolPressureMonitor raises a platform alert when the platform database pool
// stays at its ceiling (EXC-746). The platform has no Prometheus, so the rule
// lives here and goes through the same alerting path as the pod-pressure check.
type PoolPressureMonitor struct {
	stats    func() sql.DBStats
	alerts   *AlertingService
	now      func() time.Time
	notifier poolAlertNotifier
	metric   string
	leader   *Leadership
	beats    ReplicaHeartbeats
	every    time.Duration // sample period; zero is poolSampleEvery
	replica  string

	mu    sync.Mutex
	since time.Time // when the pool was last seen reaching the ceiling; zero when below it
	busy  atomic.Bool
	// sweeping keeps a sweep from joining one still waiting for the database.
	sweeping atomic.Bool
}

// poolAlertNotifier is satisfied by the admin alert mail (AlertNotifier).
type poolAlertNotifier interface {
	Notify(ctx context.Context, change AlertChange)
}

// NewPoolPressureMonitor watches the pool whose counters stats returns.
func NewPoolPressureMonitor(stats func() sql.DBStats, alerts *AlertingService, now func() time.Time) *PoolPressureMonitor {
	return &PoolPressureMonitor{stats: stats, alerts: alerts, now: now, metric: poolMetric}
}

// SetReplica keys the alert to one replica. The pool is a per-process fact:
// under one shared key the replica whose pool is fine would resolve the alert
// of the replica whose pool is full, on every sample.
func (m *PoolPressureMonitor) SetReplica(replica string) {
	m.replica = replica
	if replica != "" {
		m.metric = poolMetric + "/" + replica
	}
}

// ReplicaHeartbeats is the shared record of which replicas are alive. It must
// not go through the platform pool this monitor watches.
type ReplicaHeartbeats interface {
	Beat(ctx context.Context, replica string) error
	// Ages is how long ago each replica last beat, by the database's clock.
	Ages(ctx context.Context) (map[string]time.Duration, error)
}

// SetHeartbeats makes this replica check in, so the leader can tell a replica
// that is gone from one that is only starved.
func (m *PoolPressureMonitor) SetHeartbeats(beats ReplicaHeartbeats) { m.beats = beats }

// Beat records that this replica is alive.
func (m *PoolPressureMonitor) Beat(ctx context.Context) {
	if m.beats == nil || m.replica == "" {
		return
	}
	if err := m.beats.Beat(ctx, m.replica); err != nil {
		log.Printf("WARN: pool pressure heartbeat: %v", err)
	}
}

// PoolWiring says which of the monitor's collaborators are in place.
type PoolWiring struct{ Notifier, Heartbeats, Leadership bool }

// Wired reports what the monitor was given, for the wiring tests.
func (m *PoolPressureMonitor) Wired() PoolWiring {
	return PoolWiring{Notifier: m.notifier != nil, Heartbeats: m.beats != nil, Leadership: m.leader != nil}
}

// SetLeadership lets the leading replica resolve the alerts of replicas that
// have gone away, which nothing else would ever resolve.
func (m *PoolPressureMonitor) SetLeadership(leader *Leadership) { m.leader = leader }

// SetNotifier sends every raised or resolved alert on; without one it is only recorded.
func (m *PoolPressureMonitor) SetNotifier(notifier poolAlertNotifier) { m.notifier = notifier }

// Sample reads the pool once: it raises after poolFullFor at the ceiling and
// resolves as soon as a connection is free again.
func (m *PoolPressureMonitor) Sample(ctx context.Context) {
	stats := m.stats()
	now := m.now()
	atCeiling := stats.MaxOpenConnections > 0 && stats.InUse >= stats.MaxOpenConnections

	m.mu.Lock()
	switch {
	case !atCeiling:
		m.since = time.Time{}
	case m.since.IsZero():
		m.since = now
	}
	breached := atCeiling && now.Sub(m.since) >= poolFullFor
	m.mu.Unlock()

	change := m.alerts.Track("", m.metric, breached, func() domain.Alert {
		percent := float64(stats.InUse) / float64(stats.MaxOpenConnections) * 100
		return domain.Alert{
			ID: fmt.Sprintf("platform.db_pool-%d", now.UnixNano()), Severity: "CRITICAL",
			Message: fmt.Sprintf("Provisioning has used all %d platform database connections for %d minutes (%d waiting requests so far); requests that need the database are refused with 503",
				stats.MaxOpenConnections, int(poolFullFor.Minutes()), stats.WaitCount),
			Value: &percent, Timestamp: &domain.FlexTime{Time: now},
		}
	})
	if m.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		m.notifier.Notify(ctx, change)
	}
}

// SweepStale resolves, on the leading replica, the pool alert of every replica
// whose heartbeat stopped: pods often restart right after exhausting the pool,
// and nothing else would ever resolve their alert. A replica that is only
// starved keeps beating, so its alert stays however long the pool stays full.
// The alert from before alerts were per replica has no replica to ask; it goes
// once it is older than a rollout.
func (m *PoolPressureMonitor) SweepStale(ctx context.Context) {
	if m.leader == nil || m.beats == nil {
		return
	}
	leading, err := m.leader.IsLeader(ctx)
	if err != nil || !leading {
		return
	}
	ages, err := m.beats.Ages(ctx)
	if err != nil {
		log.Printf("WARN: pool pressure heartbeats unreadable, no alert resolved: %v", err)
		return
	}
	now := m.now()
	for _, alert := range m.alerts.ResolveOpenPlatform(func(alert domain.Alert) bool { return orphaned(alert, ages, now) }) {
		if m.notifier != nil {
			m.notifier.Notify(ctx, AlertChange{Resolved: &alert})
		}
	}
}

func orphaned(alert domain.Alert, ages map[string]time.Duration, now time.Time) bool {
	switch {
	case alert.Metric == poolMetric:
		return alert.Timestamp != nil && now.Sub(alert.Timestamp.Time) > poolLegacyGrace
	case strings.HasPrefix(alert.Metric, poolMetric+"/"):
		age, beating := ages[strings.TrimPrefix(alert.Metric, poolMetric+"/")]
		return !beating || age > poolHeartbeatStaleAfter
	}
	return false
}

// Run samples until ctx ends. Recording or mailing an alert needs a database
// connection, which is the thing that ran out, so a sample that is still
// waiting for one is never joined by another.
func (m *PoolPressureMonitor) Run(ctx context.Context) {
	every := m.every
	if every <= 0 {
		every = poolSampleEvery
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	m.Beat(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.Beat(ctx)
			spawnUnlessRunning(&m.busy, func() { m.Sample(ctx) })
			spawnUnlessRunning(&m.sweeping, func() { m.SweepStale(ctx) })
		}
	}
}

func spawnUnlessRunning(running *atomic.Bool, work func()) {
	if running.CompareAndSwap(false, true) {
		go func() {
			defer running.Store(false)
			work()
		}()
	}
}
