package warmpool

import (
	"testing"
	"time"
)

var sampleClock = time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC)

func minute(n int) time.Time { return sampleClock.Add(time.Duration(n) * time.Minute) }

// quiet is a database whose only sessions are the engine's idle pool connection
// (it last ran a ping) and the CDC watcher's replication session.
func quiet(at time.Time, calls int64) ActivitySample {
	return ActivitySample{At: at, Calls: calls, Backends: []Backend{
		{Started: minute(-20), Changed: at.Add(-10 * time.Second), State: "idle"},
		{Started: minute(-60), Changed: minute(-60), State: "active", Platform: true},
	}}
}

func TestActivity_AFirstSampleIsActivity(t *testing.T) {
	if !Active(nil, quiet(minute(0), 100)) {
		t.Fatal("a first sample read as idle")
	}
}

// The engine's minimumIdle(1) connection and the watcher's session are open all
// the time; pings and the watcher's streaming are not activity.
func TestActivity_TheEnginesIdlePoolAndTheWatcherAreNotActivity(t *testing.T) {
	if Active(ptr(quiet(minute(0), 100)), quiet(minute(1), 100)) {
		t.Fatal("an idle pool and the watcher read as activity")
	}
}

func TestActivity_AStatementRunningNowIsActivity(t *testing.T) {
	cur := quiet(minute(1), 100)
	// A long statement started before the previous sample: its state has not
	// changed since, and it reads no new rows yet.
	cur.Backends[0] = Backend{Started: minute(-20), Changed: minute(-5), State: "active", Work: true}
	if !Active(ptr(quiet(minute(0), 100)), cur) {
		t.Fatal("a running statement read as idle")
	}
}

// A ping in flight is housekeeping, not work.
func TestActivity_APingInFlightIsNotActivity(t *testing.T) {
	cur := quiet(minute(1), 100)
	cur.Backends[0].State = "active"
	if Active(ptr(quiet(minute(0), 100)), cur) {
		t.Fatal("a ping read as activity")
	}
}

// An open transaction holds locks and a snapshot: never put it to sleep.
func TestActivity_AnOpenTransactionIsActivity(t *testing.T) {
	cur := quiet(minute(1), 100)
	cur.Backends[0].State = "idle in transaction"
	if !Active(ptr(quiet(minute(0), 100)), cur) {
		t.Fatal("an open transaction read as idle")
	}
}

func TestActivity_AStatementFinishedSinceTheLastSampleIsActivity(t *testing.T) {
	cur := quiet(minute(1), 100)
	cur.Backends[0] = Backend{Started: minute(-20), Changed: minute(0).Add(30 * time.Second), State: "idle", Work: true}
	if !Active(ptr(quiet(minute(0), 100)), cur) {
		t.Fatal("a finished statement read as idle")
	}
	cur.Backends[0].Changed = minute(0).Add(-time.Second)
	if Active(ptr(quiet(minute(0), 100)), cur) {
		t.Fatal("a statement from before the last sample read as new activity")
	}
}

// The platform's own sessions doing real work (a watcher, CNPG) are not the
// customer's activity.
func TestActivity_ThePlatformsOwnWorkIsNotActivity(t *testing.T) {
	cur := quiet(minute(1), 100)
	cur.Backends[1] = Backend{Started: minute(-60), Changed: minute(1), State: "active", Work: true, Platform: true}
	if Active(ptr(quiet(minute(0), 100)), cur) {
		t.Fatal("the platform's work read as activity")
	}
}

// A client connected, queried and left between two samples: only the statement
// count saw it.
func TestActivity_AClientThatCameAndWentIsActivity(t *testing.T) {
	if !Active(ptr(quiet(minute(0), 100)), quiet(minute(1), 101)) {
		t.Fatal("a client's statement read as idle")
	}
}

// The engine replaces its pool connection every 15 minutes, and the scheduler
// and the sampler connect on their own: a new session alone is not activity.
func TestActivity_ANewSessionWithNoClientStatementIsNotActivity(t *testing.T) {
	cur := quiet(minute(1), 100)
	cur.Backends[0] = Backend{Started: minute(0).Add(20 * time.Second), Changed: minute(0).Add(20 * time.Second), State: "idle"}
	if Active(ptr(quiet(minute(0), 100)), cur) {
		t.Fatal("a replacement connection read as activity")
	}
}

// A restart or a stats reset sends the counters back; nothing can be compared.
func TestActivity_CountersThatWentBackAreActivity(t *testing.T) {
	prev := quiet(minute(0), 100)
	if !Active(&prev, quiet(minute(1), 99)) {
		t.Error("a count that went back read as idle")
	}
	reset := quiet(minute(1), 100)
	reset.StatsReset = 42
	if !Active(&prev, reset) {
		t.Error("a stats reset read as idle")
	}
}

func ptr(s ActivitySample) *ActivitySample { return &s }

func TestIdleTracker_CountsIdleTimeFromTheLastActivity(t *testing.T) {
	tracker := NewIdleTracker()
	if idle := tracker.Observe("ns/a", quiet(minute(0), 100), minute(0)); idle != 0 {
		t.Fatalf("first sample idle %v", idle)
	}
	tracker.Observe("ns/a", quiet(minute(1), 100), minute(1))
	if idle := tracker.Observe("ns/a", quiet(minute(31), 100), minute(31)); idle != 31*time.Minute {
		t.Fatalf("idle %v", idle)
	}
	if idle := tracker.Observe("ns/a", quiet(minute(32), 101), minute(32)); idle != 0 {
		t.Fatalf("activity did not reset the idle time: %v", idle)
	}
}

// A sample that could not be read counts as activity: a wrong idle cuts a user.
func TestIdleTracker_AnUnreadableSampleIsActivity(t *testing.T) {
	tracker := NewIdleTracker()
	tracker.Observe("ns/a", quiet(minute(0), 100), minute(0))
	tracker.Unreadable("ns/a", minute(40))
	if idle := tracker.Observe("ns/a", quiet(minute(41), 100), minute(41)); idle != 0 {
		t.Fatalf("idle %v after an unreadable sample", idle)
	}
}

// A database the pass no longer sees (asleep, deleted) is forgotten, so its next
// wake starts a fresh count.
func TestIdleTracker_ForgetsDatabasesItNoLongerSees(t *testing.T) {
	tracker := NewIdleTracker()
	tracker.Observe("ns/a", quiet(minute(0), 100), minute(0))
	tracker.Observe("ns/b", quiet(minute(0), 100), minute(0))
	tracker.Retain(map[string]bool{"ns/b": true})
	if idle := tracker.Observe("ns/a", quiet(minute(40), 100), minute(40)); idle != 0 {
		t.Fatalf("a forgotten database kept its idle time: %v", idle)
	}
	if idle := tracker.Observe("ns/b", quiet(minute(40), 100), minute(40)); idle != 40*time.Minute {
		t.Fatalf("a retained database lost its idle time: %v", idle)
	}
}
