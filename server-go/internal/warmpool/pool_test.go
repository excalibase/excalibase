package warmpool

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

var (
	soldSize = Size{CPUMilli: 500, MemBytes: 512 * mib}
	warmSize = Size{CPUMilli: 20, MemBytes: 128 * mib}
)

func testDatabase() Database {
	return Database{ProjectID: "abc", Namespace: testNamespace, Cluster: testCluster, Pod: testPod, Sold: soldSize}
}

// fakeSteps plays CNPG and the kubelet: a fence stops Postgres, hibernation
// removes the pod, a resize is applied unless told otherwise.
type fakeSteps struct {
	log        []string
	fenced     bool
	hibernated bool
	pod        PodState
	running    bool // postgres
	suspended  bool
	// neverApply leaves every resize pending; infeasible marks it so.
	neverApply bool
	infeasible bool
	failFence  error
	failStop   error
	// readyLag is how many pod reads still say Ready after the fence: the
	// kubelet notices at its next readiness probe.
	readyLag int
}

func warmSteps() *fakeSteps {
	return &fakeSteps{fenced: true, pod: PodState{Exists: true, Running: true, Node: testNode, Allocated: warmSize, Requested: warmSize, Settled: true}}
}

func awakeSteps() *fakeSteps {
	return &fakeSteps{running: true, pod: PodState{Exists: true, Running: true, Ready: true, Node: testNode, Allocated: soldSize, Requested: soldSize, Settled: true}}
}

func (f *fakeSteps) note(entry string) { f.log = append(f.log, entry) }

func (f *fakeSteps) Cluster(context.Context, string, string) (ClusterState, error) {
	return ClusterState{Fenced: f.fenced, Hibernated: f.hibernated}, nil
}

func (f *fakeSteps) SetFence(_ context.Context, _ Lease, _ Database, on bool, _ time.Time) error {
	if f.failFence != nil {
		return f.failFence
	}
	f.fenced = on
	if on {
		f.note("fence")
		f.running, f.pod.Ready = false, f.readyLag > 0 && f.pod.Ready
		return nil
	}
	f.note("unfence")
	if f.pod.Exists {
		f.running, f.pod.Ready = true, true
	}
	return nil
}

func (f *fakeSteps) SetHibernation(_ context.Context, _ Lease, _ string, on bool) error {
	f.hibernated = on
	if on {
		f.note("hibernate")
		f.pod, f.running = PodState{}, false
		return nil
	}
	f.note("unhibernate")
	// CNPG creates the pod at the Cluster's size; it starts fenced.
	f.pod = PodState{Exists: true, Running: true, Node: testNode, Allocated: soldSize, Requested: soldSize, Settled: true}
	f.running = !f.fenced
	f.pod.Ready = f.running
	return nil
}

func (f *fakeSteps) Resize(_ context.Context, _ Lease, _ string, size Size) error {
	f.note("resize " + sizeName(size))
	switch {
	case f.infeasible:
		f.pod.Settled, f.pod.Infeasible = false, true
	case f.neverApply:
		f.pod.Settled = false
	default:
		f.pod.Allocated, f.pod.Requested = size, size
	}
	return nil
}

func (f *fakeSteps) StampPod(context.Context, Lease, string) error {
	f.note("stamp")
	return nil
}

func (f *fakeSteps) Pod(context.Context, string, string) (PodState, error) {
	if f.pod.Allocated == soldSize && f.pod.Settled {
		f.note("pod at sold size")
	}
	read := f.pod
	if f.pod.Ready && f.fenced {
		if f.readyLag--; f.readyLag <= 0 {
			f.pod.Ready = false
		}
	}
	return read, nil
}

func (f *fakeSteps) PostgresStopped(context.Context, string, string) (bool, error) {
	return !f.running, nil
}

func (f *fakeSteps) SetBackupsSuspended(_ context.Context, _, _ string, suspended bool) error {
	f.suspended = suspended
	if suspended {
		f.note("suspend backups")
	} else {
		f.note("resume backups")
	}
	return nil
}

func (f *fakeSteps) StopReplication(context.Context, string, string) error {
	f.note("stop replication")
	return f.failStop
}

func sizeName(size Size) string {
	if size == soldSize {
		return "sold"
	}
	if size == warmSize {
		return "warm"
	}
	return "other"
}

type fakeLeases struct {
	taken, released int
	renewErr        error
	takeErr         error
	releaseErr      error
}

func (l *fakeLeases) Take(_ context.Context, disk DiskID, holder string) (Lease, error) {
	if l.takeErr != nil {
		return Lease{}, l.takeErr
	}
	l.taken++
	return Lease{Disk: disk, Holder: holder, Token: int64(l.taken)}, nil
}

func (l *fakeLeases) Renew(context.Context, Lease) error { return l.renewErr }

func (l *fakeLeases) Release(context.Context, Lease) error {
	l.released++
	return l.releaseErr
}

// fakeAttacher fails the call numbered failOn (1-based).
type fakeAttacher struct {
	steps  *fakeSteps
	calls  int
	failOn int
}

func (a *fakeAttacher) Attach(context.Context, Lease, Target) error {
	a.calls++
	a.steps.note("attach")
	if a.calls == a.failOn {
		return ErrDiskInUse
	}
	return nil
}

func (a *fakeAttacher) Detach(context.Context, Lease, Target) error { return nil }

type memRecorder struct{ records []StepRecord }

func (m *memRecorder) Step(_ context.Context, record StepRecord) {
	m.records = append(m.records, record)
}

type poolWorld struct {
	steps    *fakeSteps
	leases   *fakeLeases
	attacher *fakeAttacher
	record   *memRecorder
	pool     *Pool
	woken    []string
	// paused makes Active answer that the owner paused the project.
	paused bool
	// activeAsked counts Active's calls; activeUnleased those made without the lease.
	activeAsked, activeUnleased int
	activeErr                   error
}

func newPoolWorld(t *testing.T, steps *fakeSteps) *poolWorld {
	t.Helper()
	w := &poolWorld{steps: steps, leases: &fakeLeases{}, attacher: &fakeAttacher{steps: steps}, record: &memRecorder{}}
	clock := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	pool, err := NewPool(PoolConfig{
		Leases: w.leases, Attacher: w.attacher, Steps: steps, Record: w.record, Holder: "replica-1", Warm: warmSize,
		Timeouts: Timeouts{Poll: time.Millisecond, Stop: time.Second, Start: time.Second, Resize: time.Second, Ready: time.Second},
		Now: func() time.Time {
			clock = clock.Add(100 * time.Millisecond)
			return clock
		},
		AfterWake: func(_ context.Context, db Database) error {
			w.woken = append(w.woken, db.ProjectID)
			return nil
		},
		Active: func(context.Context, string) (bool, error) {
			w.activeAsked++
			if w.leases.taken == w.leases.released {
				w.activeUnleased++
			}
			return !w.paused, w.activeErr
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	w.pool = pool
	return w
}

// actions is the log without the read notes, once a wake's background work is done.
func (w *poolWorld) actions() []string {
	w.pool.WaitWatchers()
	var out []string
	for _, entry := range w.steps.log {
		if entry != "pod at sold size" {
			out = append(out, entry)
		}
	}
	return out
}

func indexOf(t *testing.T, log []string, entry string) int {
	t.Helper()
	i := slices.Index(log, entry)
	if i < 0 {
		t.Fatalf("%q never happened: %v", entry, log)
	}
	return i
}

// Seen on k3d: Postgres is gone seconds before the kubelet's readiness probe
// notices. A sleep that returned then would leave a stale Ready for the next
// wake to trust before Postgres serves again.
func TestSleepWarmEndsOnlyOnceThePodReadsNotReady(t *testing.T) {
	steps := awakeSteps()
	steps.readyLag = 3
	w := newPoolWorld(t, steps)
	if err := w.pool.SleepWarm(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
	if w.steps.pod.Ready {
		t.Fatal("the sleep ended while the pod still read Ready")
	}
}

func TestSleepWarmStopsServingThenShrinksTheStoppedPod(t *testing.T) {
	w := newPoolWorld(t, awakeSteps())
	if err := w.pool.SleepWarm(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
	want := []string{"suspend backups", "stop replication", "fence", "resize warm"}
	if got := w.actions(); !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
	if !w.steps.pod.Holds(warmSize) || w.leases.released != 1 {
		t.Fatalf("pod %+v, released %d", w.steps.pod, w.leases.released)
	}
	if len(w.record.records) != 1 || w.record.records[0].Action != ActionSleepWarm || w.record.records[0].Err != nil {
		t.Fatalf("records %+v", w.record.records)
	}
}

// A fence that was not set leaves the database serving: its backup comes back.
func TestSleepHandsTheBackupBackWhenTheFenceFails(t *testing.T) {
	steps := awakeSteps()
	steps.failFence = storage.ErrWarmDiskLeaseLost
	w := newPoolWorld(t, steps)
	if err := w.pool.SleepWarm(context.Background(), testDatabase()); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("got %v", err)
	}
	if steps.suspended {
		t.Fatal("the backup stayed off on a database that still serves")
	}
}

func TestSleepColdHibernatesTheFencedDatabase(t *testing.T) {
	w := newPoolWorld(t, awakeSteps())
	if err := w.pool.SleepCold(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
	want := []string{"suspend backups", "stop replication", "fence", "hibernate"}
	if got := w.actions(); !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
	if !w.steps.fenced || w.steps.pod.Exists {
		t.Fatalf("fenced %v, pod %+v", w.steps.fenced, w.steps.pod)
	}
}

// The owner's rule: an awake database holds its full sold size before it serves.
func TestWakeGrowsToTheSoldSizeBeforeTheFenceLifts(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	if err := wakeAndWait(t, w); err != nil {
		t.Fatal(err)
	}
	want := []string{"attach", "resize sold", "attach", "stamp", "unfence", "resume backups"}
	if got := w.actions(); !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
	// The kubelet reported the sold size applied before the fence lifted.
	if indexOf(t, w.steps.log, "pod at sold size") > indexOf(t, w.steps.log, "unfence") {
		t.Fatalf("unfenced before the size was applied: %v", w.steps.log)
	}
	if !slices.Equal(w.woken, []string{"abc"}) {
		t.Fatalf("after-wake ran for %v", w.woken)
	}
}

func TestWakeNeverLiftsTheFenceOnAPodTheKubeletDidNotGrow(t *testing.T) {
	steps := warmSteps()
	steps.neverApply = true
	w := newPoolWorld(t, steps)
	if err := w.pool.Wake(context.Background(), testDatabase()); !errors.Is(err, ErrStepTimeout) {
		t.Fatalf("got %v", err)
	}
	if slices.Contains(steps.log, "unfence") || !steps.fenced {
		t.Fatalf("the fence lifted on a pod at its warm size: %v", steps.log)
	}
}

func TestWakeStopsFencedWhenTheNodeCannotGrowThePod(t *testing.T) {
	steps := warmSteps()
	steps.infeasible = true
	w := newPoolWorld(t, steps)
	if err := w.pool.Wake(context.Background(), testDatabase()); !errors.Is(err, ErrResizeInfeasible) {
		t.Fatalf("got %v", err)
	}
	if slices.Contains(steps.log, "unfence") {
		t.Fatalf("unfenced: %v", steps.log)
	}
}

// Review of PR 1001: a pod can mount the claim during the grow. The disk is
// checked again right before the fence lifts.
func TestWakeChecksTheDiskAgainRightBeforeTheFenceLifts(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	w.attacher.failOn = 2
	if err := w.pool.Wake(context.Background(), testDatabase()); !errors.Is(err, ErrDiskInUse) {
		t.Fatalf("got %v", err)
	}
	if slices.Contains(w.steps.log, "unfence") {
		t.Fatalf("unfenced with another pod on the disk: %v", w.steps.log)
	}
}

func TestWakeStopsWhenTheLeaseCannotBeRenewed(t *testing.T) {
	steps := warmSteps()
	steps.neverApply = true
	w := newPoolWorld(t, steps)
	w.leases.renewErr = storage.ErrWarmDiskLeaseLost
	if err := w.pool.Wake(context.Background(), testDatabase()); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("got %v", err)
	}
	if slices.Contains(steps.log, "unfence") {
		t.Fatalf("unfenced without the lease: %v", steps.log)
	}
}

// A cold database's pod is created by CNPG at its sold size, fenced; it is
// still checked at that size before the fence lifts.
func TestWakeFromColdStartsTheFencedPodFirst(t *testing.T) {
	steps := &fakeSteps{fenced: true, hibernated: true}
	w := newPoolWorld(t, steps)
	if err := w.pool.Wake(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
	w.pool.WaitWatchers() // the backup resumes after the answer
	want := []string{"unhibernate", "attach", "resize sold", "attach", "stamp", "unfence", "resume backups"}
	if got := w.actions(); !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
}

// Only a database the pool fenced is woken by it: a paused project is not.
func TestWakeRefusesADatabaseThePoolDidNotPutToSleep(t *testing.T) {
	for name, steps := range map[string]*fakeSteps{
		"awake":  awakeSteps(),
		"paused": {hibernated: true},
	} {
		w := newPoolWorld(t, steps)
		if err := w.pool.Wake(context.Background(), testDatabase()); !errors.Is(err, ErrNotPoolDatabase) {
			t.Errorf("%s: got %v", name, err)
		}
		if len(w.actions()) != 0 {
			t.Errorf("%s: acted %v", name, w.actions())
		}
	}
}

func TestWarmStartsAColdDatabaseFencedAndShrinksIt(t *testing.T) {
	steps := &fakeSteps{fenced: true, hibernated: true}
	w := newPoolWorld(t, steps)
	if err := w.pool.Warm(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
	if got, want := w.actions(), []string{"unhibernate", "resize warm"}; !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
	if steps.running || !steps.pod.Holds(warmSize) {
		t.Fatalf("running %v, pod %+v", steps.running, steps.pod)
	}
}

func TestWarmRefusesAnAwakeDatabase(t *testing.T) {
	w := newPoolWorld(t, awakeSteps())
	if err := w.pool.Warm(context.Background(), testDatabase()); !errors.Is(err, ErrNotPoolDatabase) {
		t.Fatalf("got %v", err)
	}
	if len(w.actions()) != 0 {
		t.Fatalf("acted %v", w.actions())
	}
}

func TestCoolHibernatesAWarmDatabaseAndKeepsTheFence(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	if err := w.pool.Cool(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
	if got := w.actions(); !slices.Equal(got, []string{"hibernate"}) || !w.steps.fenced {
		t.Fatalf("steps %v fenced %v", got, w.steps.fenced)
	}
}

func TestCoolRefusesAnAwakeDatabase(t *testing.T) {
	w := newPoolWorld(t, awakeSteps())
	if err := w.pool.Cool(context.Background(), testDatabase()); !errors.Is(err, ErrNotPoolDatabase) {
		t.Fatalf("got %v", err)
	}
}

func TestEveryActionIsRecordedWithItsOutcome(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	w.leases.takeErr = storage.ErrWarmDiskLeased
	if err := w.pool.Wake(context.Background(), testDatabase()); !errors.Is(err, storage.ErrWarmDiskLeased) {
		t.Fatalf("got %v", err)
	}
	if len(w.record.records) != 1 || !errors.Is(w.record.records[0].Err, storage.ErrWarmDiskLeased) {
		t.Fatalf("records %+v", w.record.records)
	}
	if len(w.actions()) != 0 {
		t.Fatalf("acted without the lease: %v", w.actions())
	}
}

func TestPoolRefusesABadDatabase(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	bad := testDatabase()
	bad.Sold = Size{}
	if err := w.pool.Wake(context.Background(), bad); !errors.Is(err, ErrInvalidDisk) {
		t.Fatalf("got %v", err)
	}
	noProject := testDatabase()
	noProject.ProjectID = ""
	if err := w.pool.SleepWarm(context.Background(), noProject); !errors.Is(err, ErrInvalidDisk) {
		t.Fatalf("got %v", err)
	}
}

func TestNewPoolNeedsItsParts(t *testing.T) {
	steps := warmSteps()
	good := PoolConfig{Leases: &fakeLeases{}, Attacher: &fakeAttacher{steps: steps}, Steps: steps, Record: &memRecorder{}, Holder: "h", Warm: warmSize,
		Timeouts: Timeouts{Poll: 1, Stop: 1, Start: 1, Resize: 1, Ready: 1},
		Active:   func(context.Context, string) (bool, error) { return true, nil }}
	if _, err := NewPool(good); err != nil {
		t.Fatal(err)
	}
	breaks := map[string]func(*PoolConfig){
		"leases":  func(c *PoolConfig) { c.Leases = nil },
		"holder":  func(c *PoolConfig) { c.Holder = "" },
		"warm":    func(c *PoolConfig) { c.Warm = Size{} },
		"timeout": func(c *PoolConfig) { c.Timeouts.Ready = 0 },
		"active":  func(c *PoolConfig) { c.Active = nil },
	}
	for name, mutate := range breaks {
		cfg := good
		mutate(&cfg)
		if _, err := NewPool(cfg); err == nil || !strings.Contains(err.Error(), "warmpool") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// The watchers were stopped and the fence did not land: the database still
// serves, so its watchers must come back, or change events are lost to realtime
// and CDC (review of PR 1004, finding 2).
func TestSleepRestartsTheWatchersWhenTheFenceFails(t *testing.T) {
	for name, steps := range map[string]*fakeSteps{
		"fence fails": {running: true, failFence: storage.ErrWarmDiskLeaseLost, pod: awakeSteps().pod},
		"stop fails":  {running: true, failStop: errors.New("watcher delete refused"), pod: awakeSteps().pod},
	} {
		w := newPoolWorld(t, steps)
		if err := w.pool.SleepWarm(context.Background(), testDatabase()); err == nil {
			t.Fatalf("%s: the sleep passed", name)
		}
		if len(w.woken) != 1 || w.woken[0] != "abc" {
			t.Fatalf("%s: watchers restarted for %v", name, w.woken)
		}
		if steps.suspended {
			t.Fatalf("%s: the backup stayed off", name)
		}
	}
}

// With nothing wired to restart the watchers, a failed sleep says so loudly
// rather than leave a serving database silently without them.
func TestSleepFailsLoudlyWhenNothingRestartsTheWatchers(t *testing.T) {
	steps := awakeSteps()
	steps.failFence = storage.ErrWarmDiskLeaseLost
	w := newPoolWorld(t, steps)
	w.pool.cfg.AfterWake = nil
	err := w.pool.SleepWarm(context.Background(), testDatabase())
	if !errors.Is(err, ErrWatchersStopped) || !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("got %v", err)
	}
}

// A warm that fails after the pod came back hibernates the database again, so
// no full-size pod is left that the planner counts as warm and nothing shrinks
// (review of PR 1004, finding 6).
func TestWarmHibernatesAgainWhenThePodIsNotShrunk(t *testing.T) {
	for name, steps := range map[string]*fakeSteps{
		"resize never applied": {fenced: true, hibernated: true, neverApply: true},
		"resize infeasible":    {fenced: true, hibernated: true, infeasible: true},
	} {
		w := newPoolWorld(t, steps)
		if err := w.pool.Warm(context.Background(), testDatabase()); err == nil {
			t.Fatalf("%s: the warm passed", name)
		}
		if !steps.hibernated || steps.pod.Exists {
			t.Fatalf("%s: hibernated %v, pod %+v", name, steps.hibernated, steps.pod)
		}
		if got := w.actions(); got[len(got)-1] != "hibernate" {
			t.Fatalf("%s: steps %v", name, got)
		}
	}
}

// A step that landed stays reported as landed when only the release fails: the
// lease lapses on its own, and a reported failure would stop Resume before it
// publishes the woken database (review of PR 1004, round 3).
func TestPoolReportsALandedStepWhenOnlyTheReleaseFails(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	w.leases.releaseErr = storage.ErrWarmDiskLeaseLost
	if err := w.pool.Wake(context.Background(), testDatabase()); err != nil {
		t.Fatalf("a landed wake reported %v", err)
	}
	w.pool.WaitWatchers()
	if w.leases.released != 1 {
		t.Fatalf("released %d times", w.leases.released)
	}
	if len(w.record.records) != 1 || w.record.records[0].Err != nil {
		t.Fatalf("records %+v", w.record.records)
	}
}

func TestPoolReportsBothErrorsWhenTheStepAndTheReleaseFail(t *testing.T) {
	w := newPoolWorld(t, awakeSteps())
	releaseErr := errors.New("platform database down")
	w.leases.releaseErr = releaseErr
	err := w.pool.Wake(context.Background(), testDatabase())
	if !errors.Is(err, ErrNotPoolDatabase) || !errors.Is(err, releaseErr) {
		t.Fatalf("got %v", err)
	}
	if len(w.record.records) != 1 || !errors.Is(w.record.records[0].Err, releaseErr) {
		t.Fatalf("records %+v", w.record.records)
	}
}

// PodChanges tells nothing: the pool polls.
func (f *fakeSteps) PodChanges(context.Context, string, string) (<-chan struct{}, func()) {
	return nil, func() {}
}
