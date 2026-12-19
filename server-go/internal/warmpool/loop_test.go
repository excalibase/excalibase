package warmpool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

type fixedLeader struct {
	leading bool
	err     error
}

func (f fixedLeader) IsLeader(context.Context) (bool, error) { return f.leading, f.err }

type fixedCapacity struct {
	capacity k8s.ClusterCapacity
	err      error
}

func (f fixedCapacity) GetClusterCapacity(context.Context) (k8s.ClusterCapacity, error) {
	return f.capacity, f.err
}

type fixedSource struct{ candidates []Candidate }

func (f fixedSource) Sleepers(context.Context) ([]Candidate, error) { return f.candidates, nil }

type recordingPool struct {
	calls []string
	fail  map[string]error
}

func (r *recordingPool) Warm(_ context.Context, db Database) error {
	r.calls = append(r.calls, "warm "+db.ProjectID)
	return r.fail[db.ProjectID]
}

func (r *recordingPool) Cool(_ context.Context, db Database) error {
	r.calls = append(r.calls, "cool "+db.ProjectID)
	return r.fail[db.ProjectID]
}

type planGauge struct{ warm, keep, cool, deferred int }

func (p *planGauge) SetWarmPoolPlan(warm, keep, cool, deferred int) {
	*p = planGauge{warm, keep, cool, deferred}
}

func candidate(n int, warm bool, idle time.Time) Candidate {
	s := sleeper(n, warm, idle)
	return Candidate{Sleeper: s, DB: Database{ProjectID: s.Disk.Namespace, Namespace: s.Disk.Namespace, Cluster: s.Disk.Namespace + "-postgres", Pod: s.Disk.PVC, Sold: soldSize}}
}

type loopWorld struct {
	pool  *recordingPool
	gauge *planGauge
	clock time.Time
	loop  *Loop
}

func newLoopWorld(t *testing.T, leader Leader, capacity k8s.ClusterCapacity, candidates ...Candidate) *loopWorld {
	t.Helper()
	w := &loopWorld{pool: &recordingPool{fail: map[string]error{}}, gauge: &planGauge{}, clock: at(100)}
	loop, err := NewLoop(LoopConfig{
		Pool: w.pool, Source: fixedSource{candidates}, Capacity: fixedCapacity{capacity: capacity}, Leader: leader,
		Policy: testPolicy, Backoff: Backoff{Base: time.Minute, Max: 8 * time.Minute}, Metrics: w.gauge,
		Now: func() time.Time { return w.clock },
	})
	if err != nil {
		t.Fatal(err)
	}
	w.loop = loop
	return w
}

func oneNode(n k8s.NodeCapacity) k8s.ClusterCapacity {
	return k8s.ClusterCapacity{Nodes: []k8s.NodeCapacity{n}}
}

// The node has room for one warm pod; the most recent sleeper is warmed and
// the warm one that lost its place is cooled first.
func TestLoopCoolsBeforeItWarms(t *testing.T) {
	// proj-1 is small (300m): cold it needs 300m to wake, warm beside proj-2 the pool needs 1000m.
	small := candidate(1, true, at(1))
	small.Sleeper.CPUMilli = 300
	capacity := oneNode(node(990, 8*gib, 20, 128*mib))
	w := newLoopWorld(t, fixedLeader{leading: true}, capacity, small, candidate(2, false, at(50)))
	report := w.loop.Pass(context.Background())
	if len(report.Failed) != 0 || !report.Led {
		t.Fatalf("report %+v", report)
	}
	if want := []string{"cool proj-1", "warm proj-2"}; !slices.Equal(w.pool.calls, want) {
		t.Fatalf("calls %v, want %v", w.pool.calls, want)
	}
	if *w.gauge != (planGauge{warm: 1, cool: 1}) {
		t.Fatalf("gauge %+v", *w.gauge)
	}
}

func TestLoopDoesNothingOffTheLeader(t *testing.T) {
	w := newLoopWorld(t, fixedLeader{}, oneNode(node(8000, 8*gib, 0, 0)), candidate(1, false, at(1)))
	if report := w.loop.Pass(context.Background()); report.Led || len(w.pool.calls) != 0 {
		t.Fatalf("report %+v calls %v", report, w.pool.calls)
	}
	failing := newLoopWorld(t, fixedLeader{err: errors.New("lock store down")}, oneNode(node(8000, 8*gib, 0, 0)), candidate(1, false, at(1)))
	if report := failing.loop.Pass(context.Background()); len(report.Failed) != 1 || len(failing.pool.calls) != 0 {
		t.Fatalf("report %+v calls %v", report, failing.pool.calls)
	}
}

// A failed disk waits out its backoff, doubling, before it is tried again.
func TestLoopBacksOffADiskThatFailed(t *testing.T) {
	w := newLoopWorld(t, fixedLeader{leading: true}, oneNode(node(8000, 8*gib, 0, 0)), candidate(1, false, at(1)))
	w.pool.fail["proj-1"] = errors.New("pod did not start")
	w.loop.Pass(context.Background())
	w.clock = w.clock.Add(30 * time.Second)
	if report := w.loop.Pass(context.Background()); report.Deferred != 1 || len(w.pool.calls) != 1 {
		t.Fatalf("retried inside the backoff: %+v %v", report, w.pool.calls)
	}
	w.clock = w.clock.Add(time.Minute)
	w.loop.Pass(context.Background())
	if len(w.pool.calls) != 2 {
		t.Fatalf("not retried after the backoff: %v", w.pool.calls)
	}
	// Second failure: two minutes now.
	w.clock = w.clock.Add(90 * time.Second)
	if report := w.loop.Pass(context.Background()); report.Deferred != 1 {
		t.Fatalf("the backoff did not double: %+v", report)
	}
	delete(w.pool.fail, "proj-1")
	w.clock = w.clock.Add(time.Minute)
	if report := w.loop.Pass(context.Background()); report.Warmed != 1 {
		t.Fatalf("report %+v", report)
	}
	w.clock = w.clock.Add(time.Second)
	w.pool.fail["proj-1"] = errors.New("again")
	w.loop.Pass(context.Background())
	w.clock = w.clock.Add(61 * time.Second)
	if report := w.loop.Pass(context.Background()); report.Deferred != 0 {
		t.Fatalf("a success did not reset the backoff: %+v", report)
	}
}

func TestBackoffDoublesUpToItsMax(t *testing.T) {
	b := Backoff{Base: time.Minute, Max: 5 * time.Minute}
	for failures, want := range map[int]time.Duration{1: time.Minute, 2: 2 * time.Minute, 3: 4 * time.Minute, 4: 5 * time.Minute, 30: 5 * time.Minute} {
		if got := b.after(failures); got != want {
			t.Errorf("%d failures: %v, want %v", failures, got, want)
		}
	}
}

func TestLoopReportsCapacityItCannotRead(t *testing.T) {
	w := newLoopWorld(t, fixedLeader{leading: true}, k8s.ClusterCapacity{})
	w.loop.cfg.Capacity = fixedCapacity{err: errors.New("api down")}
	if report := w.loop.Pass(context.Background()); len(report.Failed) != 1 {
		t.Fatalf("report %+v", report)
	}
}

func TestNewLoopNeedsItsParts(t *testing.T) {
	good := LoopConfig{Pool: &recordingPool{}, Source: fixedSource{}, Capacity: fixedCapacity{}, Leader: fixedLeader{},
		Policy: testPolicy, Backoff: Backoff{Base: time.Second, Max: time.Minute}, Metrics: &planGauge{}}
	if _, err := NewLoop(good); err != nil {
		t.Fatal(err)
	}
	noPool := good
	noPool.Pool = nil
	badBackoff := good
	badBackoff.Backoff = Backoff{Base: time.Minute, Max: time.Second}
	badPolicy := good
	badPolicy.Policy.WakeSlots = 0
	for name, cfg := range map[string]LoopConfig{"pool": noPool, "backoff": badBackoff, "policy": badPolicy} {
		if _, err := NewLoop(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The pool cools a warm database only when the server's requests leave no room for it: the pass says which
// server, and what it had, so an operator can tell a full server from a wrong plan (a warm wake that went cold).
func TestLoopSaysWhyAServerCoolsADatabase(t *testing.T) {
	small := candidate(1, true, at(1))
	small.Sleeper.CPUMilli = 300
	n := node(990, 8*gib, 20, 128*mib)
	w := newLoopWorld(t, fixedLeader{leading: true}, oneNode(n), small, candidate(2, false, at(50)))
	report := w.loop.Pass(context.Background())
	if len(report.Cooling) != 1 {
		t.Fatalf("notes %v", report.Cooling)
	}
	for _, want := range []string{n.Name, "cooled 1 of 1 warm", fmt.Sprintf("cpu %dm requested of %dm allocatable", n.RequestedCPUMilli, n.AllocatableCPUMilli), "wake slots"} {
		if !strings.Contains(report.Cooling[0], want) {
			t.Errorf("%q is not in %q", want, report.Cooling[0])
		}
	}
}

// Nothing cooled, nothing to say.
func TestLoopSaysNothingWhenNothingCools(t *testing.T) {
	w := newLoopWorld(t, fixedLeader{leading: true}, oneNode(node(8000, 8*gib, 20, 128*mib)), candidate(1, true, at(1)))
	if report := w.loop.Pass(context.Background()); len(report.Cooling) != 0 {
		t.Fatalf("notes %v", report.Cooling)
	}
}

// A pass's log carries what an operator needs: the errors, why a server cooled databases, and the counts.
func TestLogPassSaysWhatThePassDid(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	w := newLoopWorld(t, fixedLeader{leading: true}, oneNode(node(990, 8*gib, 20, 128*mib)), candidate(1, false, at(1)))
	w.loop.logPass(PassReport{
		Warmed: 1, Cooled: 2, Deferred: 3,
		Cooling: []string{"node-a cooled 2 of 4 warm databases: cpu 900m requested of 1000m allocatable"},
		Failed:  []error{errors.New("read capacity: api down")},
	})
	for _, want := range []string{"ERROR: serverless warm pool: read capacity: api down", "node-a cooled 2 of 4 warm databases", "1 warmed, 2 cooled, 3 waiting to retry"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("%q is not in the log:\n%s", want, out.String())
		}
	}
}

// A pass that did nothing logs nothing.
func TestLogPassIsQuietWhenNothingHappened(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	w := newLoopWorld(t, fixedLeader{leading: true}, oneNode(node(990, 8*gib, 20, 128*mib)), candidate(1, false, at(1)))
	w.loop.logPass(PassReport{Led: true})
	if out.Len() != 0 {
		t.Fatalf("logged %q", out.String())
	}
}
