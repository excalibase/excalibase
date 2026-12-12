package warmpool

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// wakeInFlight is a database whose fence a wake already lifted while its route
// still says asleep: the waker holds a client for it.
func wakeInFlight(t *testing.T) *sleepFixture {
	t.Helper()
	f := newSleepFixture(t, awakeDB("a"))
	f.routes.routes["a"] = asleepRoute("a", 30001)
	f.public.toWaker["ns-a/a-postgres-public"] = "node-1@10.42.0.17"
	f.activity.samples["ns-a"] = []ActivitySample{still(f.clock)}
	return f
}

// The leader's pass must not drop the route of a wake that is still running:
// the waker's mark-awake would find no row and close the client that woke it.
func TestSleepLoop_KeepsTheRouteOfAWakeStillRunning(t *testing.T) {
	f := wakeInFlight(t)
	f.pass(0)
	f.pass(time.Minute)
	if _, routed := f.routes.routes["a"]; !routed || len(f.public.toWaker) != 1 || len(f.public.toDatabase) != 0 {
		t.Fatalf("the route of a running wake was dropped: %+v %+v", f.routes.routes, f.public)
	}
}

// Control: a wake that failed after lifting the fence leaves the database
// awake behind the waker; once the wake grace is over the port goes back.
func TestSleepLoop_GivesBackThePortOfAWakeThatNeverFinished(t *testing.T) {
	f := wakeInFlight(t)
	f.pass(0)
	f.pass(6 * time.Minute)
	if _, routed := f.routes.routes["a"]; routed || len(f.public.toWaker) != 0 {
		t.Fatalf("the port stayed on the waker: %+v %+v", f.routes.routes, f.public)
	}
}

// The pass reads every database once at its start; a wake that finished before
// the pass reached this one must not have its port sent back to the waker.
func TestSleepLoop_AStaleSnapshotDoesNotRouteAnAwakeDatabaseBack(t *testing.T) {
	db := awakeDB("a")
	db.Asleep, db.WakerNode = true, "node-1" // as the pass's snapshot read it
	f := newSleepFixture(t, db)
	f.pool.clusters["ns-a/a-postgres"] = sourceCluster("a", true, nil) // woken since
	route := asleepRoute("a", 30001)
	route.State = storage.WakerRouteAwake
	f.routes.routes["a"] = route
	f.pass(0)
	if len(f.public.toWaker) != 0 {
		t.Fatalf("an awake database's port went back to the waker: %+v", f.public)
	}
	if _, routed := f.routes.routes["a"]; routed {
		t.Fatalf("the awake route was kept: %+v", f.routes.routes["a"])
	}
}

// Control: the same snapshot with the Cluster still fenced is routed afresh.
func TestSleepLoop_ARoutedAwakeRowOfAFencedClusterIsRoutedAfresh(t *testing.T) {
	db := awakeDB("a")
	db.Asleep, db.WakerNode = true, "node-1"
	f := newSleepFixture(t, db)
	route := asleepRoute("a", 30001)
	route.State = storage.WakerRouteAwake
	f.routes.routes["a"] = route
	f.pass(0)
	if f.public.toWaker["ns-a/a-postgres-public"] == "" {
		t.Fatalf("a fenced database was not routed to the waker: %+v", f.public)
	}
}

// A Cluster that cannot be read again is no answer: nothing is moved.
func TestSleepLoop_AnUnreadableClusterMovesNothing(t *testing.T) {
	db := awakeDB("a")
	db.Asleep = true
	f := newSleepFixture(t, db)
	delete(f.pool.clusters, "ns-a/a-postgres")
	f.pass(0)
	if len(f.public.toWaker) != 0 || len(f.public.toDatabase) != 0 || len(f.routes.routes) != 0 {
		t.Fatalf("something moved: %+v %+v", f.public, f.routes.routes)
	}
}

// Work that starts after the idle reading and before the fence is seen by a
// second sample: the database is not put to sleep and its port goes back.
func TestSleepLoop_WorkAfterTheIdleReadingStopsTheSleep(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	start := f.clock
	busy := quiet(start.Add(time.Hour), 5, 900)
	f.activity.samples["ns-a"] = []ActivitySample{still(start), still(start.Add(time.Hour)), busy}
	f.pass(0)
	report := f.pass(time.Hour)
	if len(f.pool.slept) != 0 || len(report.Slept) != 0 {
		t.Fatalf("slept a database that worked: %+v", report)
	}
	if _, routed := f.routes.routes["a"]; routed || len(f.public.toWaker) != 0 || len(f.public.toDatabase) != 1 {
		t.Fatalf("the port stayed on the waker: %+v %+v", f.routes.routes, f.public)
	}
}

// A sample that cannot be read before the fence counts as work too.
func TestSleepLoop_AnUnreadableSecondSampleStopsTheSleep(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	start := f.clock
	f.activity.samples["ns-a"] = []ActivitySample{still(start), still(start.Add(time.Hour)), {Tuples: -1}}
	f.pass(0)
	f.pass(time.Hour)
	if len(f.pool.slept) != 0 || len(f.public.toWaker) != 0 {
		t.Fatalf("slept on an unreadable sample: %+v", f.public)
	}
}

// A route whose project is only briefly not ACTIVE (upgrading, restoring) is
// kept: its port stays where it is until the status is read again.
func TestSleepLoop_KeepsTheRouteOfAProjectNotActiveForNow(t *testing.T) {
	f := newSleepFixture(t)
	f.loop.cfg.Source = &fixedServerless{skipped: map[string]bool{"a": true}}
	f.routes.routes["a"] = asleepRoute("a", 30001)
	f.public.toWaker["ns-a/a-postgres-public"] = "node-1@10.42.0.17"
	f.pass(0)
	if _, routed := f.routes.routes["a"]; !routed || len(f.public.toDatabase) != 0 {
		t.Fatalf("routes %+v, public %+v", f.routes.routes, f.public)
	}
}
