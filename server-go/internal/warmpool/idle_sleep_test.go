package warmpool

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

type fixedServerless struct {
	dbs     []ServerlessDB
	skipped map[string]bool
}

func (f *fixedServerless) Serverless(context.Context) (ServerlessList, error) {
	return ServerlessList{DBs: f.dbs, Skipped: f.skipped}, nil
}

// scriptedActivity answers each database's samples in turn; a sample with
// Calls < 0 is unreadable.
type scriptedActivity struct {
	samples map[string][]ActivitySample
}

func (s *scriptedActivity) Sample(_ context.Context, namespace, _ string) (ActivitySample, error) {
	queue := s.samples[namespace]
	if len(queue) == 0 {
		return ActivitySample{}, errors.New("no sample")
	}
	next := queue[0]
	if len(queue) > 1 {
		s.samples[namespace] = queue[1:]
	}
	if next.Calls < 0 {
		return ActivitySample{}, errors.New("psql failed")
	}
	return next, nil
}

// still is a sample with no client work since at.
func still(at time.Time) ActivitySample { return quiet(at, 100) }

type sleepRecorder struct {
	slept []string
	err   error
	// fenceOnError leaves the database asleep although the sleep errs.
	fenceOnError bool
	// unreadable makes the Cluster unreadable once the sleep has run.
	unreadable bool
	clusters   clusterMap
}

func (s *sleepRecorder) SleepWarm(_ context.Context, db Database) error {
	s.slept = append(s.slept, db.ProjectID)
	if s.unreadable {
		delete(s.clusters, db.Namespace+"/"+db.Cluster)
	}
	if s.err != nil && !s.fenceOnError {
		return s.err
	}
	s.clusters[db.Namespace+"/"+db.Cluster] = sourceCluster(db.ProjectID, true, asleepAnnotations(db.ProjectID))
	return s.err
}

type fixedDiskNode string

func (n fixedDiskNode) DiskNode(context.Context, DiskID) (string, error)   { return string(n), nil }
func (n fixedDiskNode) DiskPods(context.Context, DiskID) ([]string, error) { return nil, nil }

// listeningRoutes is a route table whose waker listens on every port put on it.
type listeningRoutes struct {
	*memRoutes
	listen bool
}

func (l *listeningRoutes) PutWakerRoute(ctx context.Context, route storage.WakerRoute) error {
	if err := l.memRoutes.PutWakerRoute(ctx, route); err != nil {
		return err
	}
	if l.listen {
		stored := l.routes[route.ProjectID]
		now := time.Now()
		stored.WakerAddress, stored.ListeningAt = "10.42.0.17", &now
		l.routes[route.ProjectID] = stored
	}
	return nil
}

type sleepFixture struct {
	clock    time.Time
	routes   *listeningRoutes
	public   *publicRoutes
	pool     *sleepRecorder
	activity *scriptedActivity
	loop     *SleepLoop
}

func awakeDB(project string) ServerlessDB {
	return ServerlessDB{
		DB:   Database{ProjectID: project, Namespace: "ns-" + project, Cluster: project + "-postgres", Pod: project + "-postgres-1", Sold: Size{CPUMilli: 500, MemBytes: 512 << 20}},
		Port: 30001, Service: project + "-postgres-public",
	}
}

func newSleepFixture(t *testing.T, dbs ...ServerlessDB) *sleepFixture {
	t.Helper()
	f := &sleepFixture{
		clock:    time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC),
		routes:   &listeningRoutes{memRoutes: newMemRoutes(), listen: true},
		public:   newPublicRoutes(),
		activity: &scriptedActivity{samples: map[string][]ActivitySample{}},
	}
	clusters := clusterMap{}
	for _, db := range dbs {
		annotations := map[string]string(nil)
		if db.Asleep {
			annotations = asleepAnnotations(db.DB.ProjectID)
		}
		clusters[db.DB.Namespace+"/"+db.DB.Cluster] = sourceCluster(db.DB.ProjectID, true, annotations)
	}
	f.pool = &sleepRecorder{clusters: clusters}
	loop, err := NewSleepLoop(SleepLoopConfig{
		Source: &fixedServerless{dbs: dbs}, Activity: f.activity, Tracker: NewIdleTracker(), Pool: f.pool,
		Routes: f.routes, Public: f.public, Clusters: clusters, Disks: fixedDiskNode("node-1"), Leader: fixedLeader{leading: true}, Held: nothingHeld, PassGap: 24 * time.Hour,
		IdleAfter: 30 * time.Minute, ListenWait: 50 * time.Millisecond, ListenPoll: time.Millisecond,
		Now: func() time.Time { return f.clock },
	})
	if err != nil {
		t.Fatal(err)
	}
	f.loop = loop
	return f
}

// pass runs a pass with the clock moved on by step.
func (f *sleepFixture) pass(step time.Duration) SleepReport {
	f.clock = f.clock.Add(step)
	return f.loop.Pass(context.Background())
}

func TestSleepLoop_SleepsADatabaseIdleForTheSetMinutes(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	start := f.clock
	f.activity.samples["ns-a"] = []ActivitySample{still(start), still(start.Add(29 * time.Minute)), still(start.Add(30 * time.Minute))}
	if report := f.pass(0); len(report.Slept) != 0 {
		t.Fatalf("slept on the first look: %+v", report)
	}
	if report := f.pass(29 * time.Minute); len(report.Slept) != 0 || len(f.pool.slept) != 0 {
		t.Fatalf("slept before the idle minutes: %+v", report)
	}
	report := f.pass(time.Minute)
	if len(report.Slept) != 1 || len(f.pool.slept) != 1 {
		t.Fatalf("not slept after 30 idle minutes: %+v %v", report, report.Failed)
	}
	route := f.routes.routes["a"]
	if route.State != storage.WakerRouteAsleep || route.Node != "node-1" || route.Port != 30001 || route.Service != "a-postgres-public" || route.Cluster != "a-postgres" {
		t.Fatalf("route %+v", route)
	}
	if f.public.toWaker["ns-a/a-postgres-public"] != "node-1@10.42.0.17" {
		t.Fatalf("the port is not on the waker: %v", f.public.toWaker)
	}
}

func TestSleepLoop_ClientWorkKeepsADatabaseAwake(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	start := f.clock
	// Rows read at minute 20; the counters stay there after.
	f.activity.samples["ns-a"] = []ActivitySample{
		still(start), quiet(start.Add(20*time.Minute), 500), quiet(start.Add(30*time.Minute), 500), quiet(start.Add(50*time.Minute), 500),
	}
	f.pass(0)
	f.pass(20 * time.Minute)
	if f.pass(10 * time.Minute); len(f.pool.slept) != 0 {
		t.Fatal("slept 10 minutes after the last work")
	}
	if f.pass(20 * time.Minute); len(f.pool.slept) != 1 {
		t.Fatal("not slept 30 minutes after the last work")
	}
}

// An unreadable sample counts as activity: never sleep what cannot be seen.
func TestSleepLoop_AnUnreadableDatabaseStaysAwake(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	start := f.clock
	f.activity.samples["ns-a"] = []ActivitySample{still(start), {Calls: -1}, still(start.Add(31 * time.Minute))}
	f.pass(0)
	f.pass(20 * time.Minute)
	if f.pass(11 * time.Minute); len(f.pool.slept) != 0 {
		t.Fatal("slept although it could not be read 11 minutes ago")
	}
}

func TestSleepLoop_OnlyTheLeaderSleeps(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	f.loop.cfg.Leader = fixedLeader{}
	f.activity.samples["ns-a"] = []ActivitySample{still(f.clock)}
	f.pass(0)
	if report := f.pass(time.Hour); report.Led || len(f.pool.slept) != 0 {
		t.Fatalf("a follower slept: %+v", report)
	}
}

// Without a waker listening on the port the database is not slept: nothing
// would answer it.
func TestSleepLoop_NoListeningWakerNoSleep(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	f.routes.listen = false
	f.activity.samples["ns-a"] = []ActivitySample{still(f.clock)}
	f.pass(0)
	report := f.pass(time.Hour)
	if len(f.pool.slept) != 0 || len(report.Failed) != 1 {
		t.Fatalf("slept without a waker: %+v", report)
	}
	if _, routed := f.routes.routes["a"]; routed || len(f.public.toWaker) != 0 {
		t.Fatal("a route was left behind")
	}
}

// A failed sleep that left the database awake gives its port back at once.
func TestSleepLoop_AFailedSleepGivesThePortBack(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	f.pool.err = errors.New("stop timed out")
	f.activity.samples["ns-a"] = []ActivitySample{still(f.clock)}
	f.pass(0)
	report := f.pass(time.Hour)
	if len(report.Failed) != 1 || len(f.pool.slept) != 1 {
		t.Fatalf("report %+v", report)
	}
	if _, routed := f.routes.routes["a"]; routed || len(f.public.toWaker) != 0 || len(f.public.toDatabase) != 1 {
		t.Fatalf("the port stayed on the waker: %+v %+v", f.routes.routes, f.public)
	}
}

// A sleep that erred but left the database asleep keeps it on the waker.
func TestSleepLoop_ASleepThatErredButFencedKeepsTheWaker(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	f.pool.err, f.pool.fenceOnError = errors.New("record failed"), true
	f.activity.samples["ns-a"] = []ActivitySample{still(f.clock)}
	f.pass(0)
	f.pass(time.Hour)
	if f.routes.routes["a"].State != storage.WakerRouteAsleep || len(f.public.toWaker) != 1 {
		t.Fatalf("route %+v, public %+v", f.routes.routes["a"], f.public)
	}
}

// An awake database still carrying a route (woken, or a sleep cut short) gets
// its port back and the route goes; it is not slept in the same pass.
func TestSleepLoop_GivesAnAwakeDatabaseItsPortBack(t *testing.T) {
	db := awakeDB("a")
	db.WakerNode = "node-1"
	f := newSleepFixture(t, db)
	route := asleepRoute("a", 30001)
	route.State = storage.WakerRouteAwake
	f.routes.routes["a"] = route
	f.public.toWaker["ns-a/a-postgres-public"] = "node-1@10.42.0.17"
	f.activity.samples["ns-a"] = []ActivitySample{still(f.clock)}
	f.pass(0)
	if _, routed := f.routes.routes["a"]; routed || len(f.public.toWaker) != 0 {
		t.Fatalf("route %+v, public %+v", f.routes.routes, f.public)
	}
	if len(f.pool.slept) != 0 {
		t.Fatal("slept a database that just woke")
	}
}

// An asleep database whose port is not on the waker (a pass cut short) is routed.
func TestSleepLoop_RoutesAnAsleepDatabaseLeftWithoutAWaker(t *testing.T) {
	db := awakeDB("a")
	db.Asleep = true
	f := newSleepFixture(t, db)
	f.pass(0)
	if f.routes.routes["a"].State != storage.WakerRouteAsleep || f.public.toWaker["ns-a/a-postgres-public"] != "node-1@10.42.0.17" {
		t.Fatalf("route %+v, public %+v", f.routes.routes["a"], f.public)
	}
	if len(f.pool.slept) != 0 {
		t.Fatal("slept an asleep database again")
	}
}

// An asleep database already on its waker is left alone.
func TestSleepLoop_LeavesARoutedAsleepDatabaseAlone(t *testing.T) {
	db := awakeDB("a")
	db.Asleep, db.WakerNode = true, "node-1"
	f := newSleepFixture(t, db)
	f.routes.routes["a"] = asleepRoute("a", 30001)
	f.public.fail = errors.New("must not be called")
	if report := f.pass(0); len(report.Failed) != 0 {
		t.Fatalf("report %+v", report)
	}
}

// The route says asleep but the Service is not on the waker (it was re-rendered
// or routed back by hand): it is routed again.
func TestSleepLoop_RoutesAgainAServiceThatLeftTheWaker(t *testing.T) {
	db := awakeDB("a")
	db.Asleep = true
	f := newSleepFixture(t, db)
	route := asleepRoute("a", 30001)
	now := time.Now()
	route.WakerAddress, route.ListeningAt = "10.42.0.17", &now
	f.routes.routes["a"] = route
	f.routes.listen = false
	f.pass(0)
	if f.public.toWaker["ns-a/a-postgres-public"] != "node-1@10.42.0.17" {
		t.Fatalf("public %+v", f.public)
	}
}

// A pass cut short between the sleep and recording it: the route is finished.
func TestSleepLoop_FinishesARouteLeftSleeping(t *testing.T) {
	db := awakeDB("a")
	db.Asleep, db.WakerNode = true, "node-1"
	f := newSleepFixture(t, db)
	route := asleepRoute("a", 30001)
	route.State = storage.WakerRouteSleeping
	f.routes.routes["a"] = route
	f.routes.listen = false
	now := time.Now()
	route.WakerAddress, route.ListeningAt = "10.42.0.17", &now
	f.routes.routes["a"] = route
	if report := f.pass(0); len(report.Failed) != 0 || f.routes.routes["a"].State != storage.WakerRouteAsleep {
		t.Fatalf("report %+v, route %+v", report, f.routes.routes["a"])
	}
}

// A route left on another server or port is put again where the disk is now.
func TestSleepLoop_MovesARouteToWhereTheDiskIs(t *testing.T) {
	for _, stale := range []storage.WakerRoute{
		func() storage.WakerRoute { r := asleepRoute("a", 30001); r.Node = "node-2"; return r }(),
		asleepRoute("a", 30009),
	} {
		db := awakeDB("a")
		db.Asleep, db.WakerNode = true, "node-1"
		f := newSleepFixture(t, db)
		f.routes.routes["a"] = stale
		f.pass(0)
		if route := f.routes.routes["a"]; route.Node != "node-1" || route.Port != 30001 || route.State != storage.WakerRouteAsleep {
			t.Fatalf("stale %+v: route %+v", stale, route)
		}
	}
}

// A failed sleep whose Cluster cannot be read keeps the port on the waker; the
// next pass reads it again.
func TestSleepLoop_AFailedSleepOnAnUnreadableClusterKeepsTheWaker(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	f.pool.err, f.pool.unreadable = errors.New("stop timed out"), true
	f.activity.samples["ns-a"] = []ActivitySample{still(f.clock)}
	f.pass(0)
	f.pass(time.Hour)
	if _, routed := f.routes.routes["a"]; !routed || len(f.public.toWaker) != 1 {
		t.Fatalf("route %+v, public %+v", f.routes.routes, f.public)
	}
}

// An asleep database whose route says woken (slept again some other way) is
// routed afresh, so a client wakes it instead of being sent to an old address.
func TestSleepLoop_RoutesAfreshAnAsleepDatabaseWhoseRouteSaysAwake(t *testing.T) {
	db := awakeDB("a")
	db.Asleep, db.WakerNode = true, "node-1"
	f := newSleepFixture(t, db)
	route := asleepRoute("a", 30001)
	now := time.Now()
	route.State, route.DatabaseAddress, route.WakerAddress, route.ListeningAt = storage.WakerRouteAwake, "10.42.1.5:5432", "10.42.0.17", &now
	f.routes.routes["a"] = route
	f.pass(0)
	if got := f.routes.routes["a"]; got.State != storage.WakerRouteAsleep || got.DatabaseAddress != "" {
		t.Fatalf("route %+v", got)
	}
}

// A route whose project is no longer a serverless database of an ACTIVE
// project (deleted, paused, made always-on) is dropped and its port given back.
func TestSleepLoop_DropsTheRouteOfADatabaseNoLongerListed(t *testing.T) {
	f := newSleepFixture(t)
	f.routes.routes["gone"] = asleepRoute("gone", 30005)
	f.public.toWaker["ns-gone/gone-postgres-public"] = "node-1@10.42.0.17"
	if report := f.pass(0); len(report.Failed) != 0 {
		t.Fatalf("report %+v", report)
	}
	if _, routed := f.routes.routes["gone"]; routed || len(f.public.toWaker) != 0 {
		t.Fatalf("routes %+v, public %+v", f.routes.routes, f.public)
	}
}

// A database that could not be read this pass keeps its route: it may well be asleep.
func TestSleepLoop_KeepsTheRouteOfADatabaseNotReadThisPass(t *testing.T) {
	f := newSleepFixture(t)
	f.loop.cfg.Source = &fixedServerless{skipped: map[string]bool{"a": true}}
	f.routes.routes["a"] = asleepRoute("a", 30001)
	f.public.toWaker["ns-a/a-postgres-public"] = "node-1@10.42.0.17"
	f.pass(0)
	if _, routed := f.routes.routes["a"]; !routed || len(f.public.toWaker) != 1 {
		t.Fatalf("routes %+v, public %+v", f.routes.routes, f.public)
	}
}

// A held database is not put to sleep, and its idle time starts again when the hold ends.
func TestSleepLoop_AHeldDatabaseIsNotSleptAndStartsItsIdleTimeAgain(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	held := false
	f.loop.cfg.Held = func(context.Context, string) (bool, error) { return held, nil }
	start := f.clock
	f.activity.samples["ns-a"] = []ActivitySample{still(start), still(start.Add(31 * time.Minute)), still(start.Add(62 * time.Minute))}
	f.pass(0) // seen idle before the hold
	held = true
	if report := f.pass(31 * time.Minute); len(report.Slept) != 0 || len(report.Failed) != 0 || len(f.routes.routes) != 0 {
		t.Fatalf("a held database: %+v", report)
	}
	held = false
	if report := f.pass(time.Minute); len(report.Slept) != 0 {
		t.Fatalf("slept at once when the hold ended: %+v", report)
	}
}

// A hold that lands after the pass looked, before the sleep: the port comes back and nothing is reported.
func TestSleepLoop_AHoldTakenDuringThePassGivesThePortBack(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	start := f.clock
	f.activity.samples["ns-a"] = []ActivitySample{still(start), still(start.Add(31 * time.Minute))}
	f.pool.err = ErrHeld
	f.pass(0)
	report := f.pass(31 * time.Minute)
	if len(report.Slept) != 0 || len(report.Failed) != 0 || len(f.routes.routes) != 0 {
		t.Fatalf("report %+v, routes %v", report, f.routes.routes)
	}
}

// The loop cannot tell "no hold" from "not asked": it needs the holds.
func TestNewSleepLoopNeedsTheHolds(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	cfg := f.loop.cfg
	cfg.Held = nil
	if _, err := NewSleepLoop(cfg); err == nil {
		t.Fatal("a sleep loop was built that never reads a hold")
	}
}

// A pass that could not look (the platform store was down, or it did not run)
// saw nothing: idle time starts again, so nothing is slept right after it.
func TestSleepLoopStartsIdleTimeAgainAfterItCouldNotLook(t *testing.T) {
	for name, outage := range map[string]func(*sleepFixture){
		"the list failed": func(f *sleepFixture) {
			source := f.loop.cfg.Source
			f.loop.cfg.Source = failingServerless{}
			f.pass(time.Minute)
			f.loop.cfg.Source = source
		},
		"no pass ran": func(f *sleepFixture) {
			f.loop.cfg.PassGap = defaultPassGap
			f.clock = f.clock.Add(defaultPassGap)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSleepFixture(t, awakeDB("a"))
			start := f.clock
			f.activity.samples["ns-a"] = []ActivitySample{still(start)}
			f.pass(0)
			for range 29 {
				f.pass(time.Minute)
			}
			outage(f)
			if report := f.pass(time.Minute); len(report.Slept) != 0 {
				t.Fatalf("slept right after an outage: %+v", report)
			}
		})
	}
}

type failingServerless struct{}

func (failingServerless) Serverless(context.Context) (ServerlessList, error) {
	return ServerlessList{}, errors.New("store down")
}
