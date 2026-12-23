package warmpool

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// idleWorld is a fixture whose databases have all been idle past the limit at
// the next pass.
func idleWorld(t *testing.T, dbs ...ServerlessDB) *sleepFixture {
	t.Helper()
	f := newSleepFixture(t, dbs...)
	for _, db := range dbs {
		f.activity.samples[db.DB.Namespace] = []ActivitySample{still(f.clock)}
	}
	f.pass(0)
	return f
}

func TestKeepRulesAreAskedOnlyOfIdleDatabases(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	f.activity.samples["ns-a"] = []ActivitySample{still(f.clock)}
	asked := 0
	f.loop.cfg.Keep = []KeepReason{func(context.Context, Database) (string, error) { asked++; return "", nil }}
	f.pass(0)
	f.pass(29 * time.Minute)
	if asked != 0 {
		t.Fatalf("asked %d times about a database not yet idle", asked)
	}
	if report := f.pass(time.Minute); len(report.Slept) != 1 || asked != 2 {
		t.Fatalf("report %+v, asked %d", report, asked)
	}
}

func TestAKeptDatabaseStaysAwakeAndStartsItsIdleTimeAgain(t *testing.T) {
	for name, rules := range map[string][]KeepReason{
		"a reason": {func(context.Context, Database) (string, error) { return "", nil },
			func(context.Context, Database) (string, error) { return "a function", nil }},
		"a rule that fails": {func(context.Context, Database) (string, error) { return "", errors.New("store down") }},
	} {
		t.Run(name, func(t *testing.T) {
			f := idleWorld(t, awakeDB("a"))
			f.loop.cfg.Keep = rules
			if report := f.pass(30 * time.Minute); len(report.Slept) != 0 {
				t.Fatalf("slept: %+v", report)
			}
			if len(f.public.toWaker) != 0 {
				t.Fatalf("its port moved: %v", f.public.toWaker)
			}
			f.loop.cfg.Keep = nil
			if report := f.pass(29 * time.Minute); len(report.Slept) != 0 {
				t.Fatal("its idle time did not start again")
			}
			if report := f.pass(30 * time.Minute); len(report.Slept) != 1 {
				t.Fatalf("never slept: %+v", report)
			}
		})
	}
}

// A rule that hangs, context or not, keeps its database awake and holds up
// nothing else.
func TestAHangingRuleKeepsOnlyItsDatabaseAwake(t *testing.T) {
	f := idleWorld(t, awakeDB("a"), awakeDB("b"))
	release := make(chan struct{})
	defer close(release)
	f.loop.cfg.KeepTimeout = 20 * time.Millisecond
	f.loop.cfg.Keep = []KeepReason{func(_ context.Context, db Database) (string, error) {
		if db.ProjectID == "a" {
			<-release
		}
		return "", nil
	}}
	if report := f.pass(30 * time.Minute); !slices.Equal(report.Slept, []string{"b"}) {
		t.Fatalf("slept %v", report.Slept)
	}
}

func TestKeepRulesRunSideBySideWithABound(t *testing.T) {
	var dbs []ServerlessDB
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		dbs = append(dbs, awakeDB(id))
	}
	f := idleWorld(t, dbs...)
	var mu sync.Mutex
	running, most := 0, 0
	f.loop.cfg.Keep = []KeepReason{func(context.Context, Database) (string, error) {
		mu.Lock()
		running++
		most = max(most, running)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		running--
		mu.Unlock()
		return "a function", nil
	}}
	f.pass(30 * time.Minute)
	if most < 2 || most > keepSideBySide {
		t.Fatalf("%d rules ran at once, want 2 to %d", most, keepSideBySide)
	}
}

// A wake lifts the fence before the route says awake: a rule must not make the
// pass give the port back under it.
func TestAWakingDatabaseThatARuleMatchesKeepsItsRouteForTheGrace(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	f.loop.cfg.Keep = []KeepReason{func(context.Context, Database) (string, error) { return "a function", nil }}
	f.activity.samples["ns-a"] = []ActivitySample{still(f.clock)}
	if err := f.routes.PutWakerRoute(context.Background(), storage.WakerRoute{ProjectID: "a", State: storage.WakerRouteAsleep}); err != nil {
		t.Fatal(err)
	}
	if err := f.routes.MarkWakerRouteAsleep(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	f.pass(0)
	f.pass(time.Minute)
	if _, err := f.routes.WakerRouteOf(context.Background(), "a"); err != nil {
		t.Fatalf("the route went during the wake: %v", err)
	}
}

type slotExec struct {
	out string
	err error
	cmd []string
}

func (s *slotExec) ExecInPod(_ context.Context, _, _, _ string, cmd []string) (string, error) {
	s.cmd = cmd
	return s.out, s.err
}

func TestReplicationRuleAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		out, want string
		err       error
		fails     bool
	}{
		"none":       {out: "0|0\n"},
		"a reader":   {out: "2|0\n", want: ReasonReplicationReader},
		"subscribed": {out: "0|1\n", want: ReasonSubscription},
		"one column": {out: "0\n", fails: true},
		"unreadable": {out: "psql: oops", fails: true},
		"exec down":  {err: errors.New("down"), fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			exec := &slotExec{out: tc.out, err: tc.err}
			got, err := ReplicationRule(exec)(context.Background(), testDatabase())
			if (err != nil) != tc.fails || got != tc.want {
				t.Fatalf("got %q, %v", got, err)
			}
			query := strings.Join(exec.cmd, " ")
			if !strings.Contains(query, "slot_type = 'logical'") || !strings.Contains(query, "'cdc_watcher', '"+config.DocumentDBWatcherSlot+"'") {
				t.Fatalf("query %s", query)
			}
		})
	}
}

// A database slept earlier in the pass takes a while: what depends on the next
// one by then is seen.
func TestTheRulesAreAskedAgainRightBeforeEachSleep(t *testing.T) {
	f := idleWorld(t, awakeDB("a"), awakeDB("b"))
	f.loop.cfg.Keep = []KeepReason{func(_ context.Context, db Database) (string, error) {
		// A function is deployed for b while a is being put to sleep.
		if db.ProjectID == "b" && len(f.pool.slept) > 0 {
			return "a function", nil
		}
		return "", nil
	}}
	report := f.pass(30 * time.Minute)
	if !slices.Equal(report.Slept, []string{"a"}) {
		t.Fatalf("slept %v", report.Slept)
	}
	if len(f.public.toDatabase) != 1 {
		t.Fatalf("b's port was not given back: %v", f.public.toDatabase)
	}
}

// A rule that never returns is not started a second time for its database.
func TestAHangingRuleIsNotStartedAgain(t *testing.T) {
	f := idleWorld(t, awakeDB("a"))
	release := make(chan struct{})
	defer close(release)
	var started atomic.Int32
	f.loop.cfg.KeepTimeout = 10 * time.Millisecond
	f.loop.cfg.Keep = []KeepReason{func(context.Context, Database) (string, error) {
		started.Add(1)
		<-release
		return "", nil
	}}
	for range 3 {
		if report := f.pass(30 * time.Minute); len(report.Slept) != 0 {
			t.Fatalf("slept: %+v", report)
		}
	}
	if started.Load() != 1 {
		t.Fatalf("%d checks started", started.Load())
	}
}
