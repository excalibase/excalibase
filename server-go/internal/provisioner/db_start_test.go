package provisioner

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// startingEngine is a database container as it starts: what an inspect and its log show over a fake clock.
type startingEngine struct {
	*fakeEngine
	now      time.Time
	began    time.Time
	state    func(since time.Duration) ContainerState
	logLines func(since time.Duration) int
}

func (e *startingEngine) ContainerState(context.Context, string) (ContainerState, error) {
	return e.state(e.now.Sub(e.began)), nil
}

func (e *startingEngine) LogMark(context.Context, string) (string, error) {
	return strconv.Itoa(e.logLines(e.now.Sub(e.began))), nil
}

func (e *startingEngine) watch() StartWatch {
	return StartWatch{Stall: startStallLimit, Poller: Poller{Interval: time.Second, Timeout: startTotalLimit,
		Now: func() time.Time { return e.now },
		After: func(d time.Duration) <-chan time.Time {
			e.now = e.now.Add(d)
			c := make(chan time.Time, 1)
			c <- e.now
			return c
		}}}
}

func running(time.Duration) ContainerState { return ContainerState{Found: true, Running: true} }
func talking(since time.Duration) int      { return int(since / (30 * time.Second)) }
func silent(time.Duration) int             { return 1 }
func readyAfter(e *startingEngine, d time.Duration) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) { return e.now.Sub(e.began) >= d, nil }
}

// EXC-1288: a start takes as long as it takes while the container runs and says something; it ends at once
// when the container does.
func TestAwaitStart(t *testing.T) {
	for name, tc := range map[string]struct {
		state   func(time.Duration) ContainerState
		log     func(time.Duration) int
		ready   time.Duration
		want    error
		endedBy time.Duration
	}{
		"a slow start that talks": {running, talking, 7 * time.Minute, nil, 8 * time.Minute},
		"a quiet minute or two":   {running, silent, 2 * time.Minute, nil, 3 * time.Minute},
		"silent too long":         {running, silent, time.Hour, domain.ErrDatabaseStartStalled, 4 * time.Minute},
		"talks for ever":          {running, talking, time.Hour, domain.ErrDatabaseStartTooSlow, 11 * time.Minute},
		"exits": {func(since time.Duration) ContainerState {
			return ContainerState{Found: true, Running: since < 5*time.Second}
		}, talking, time.Hour, domain.ErrDatabaseStartExited, 10 * time.Second},
		"loops": {func(since time.Duration) ContainerState {
			return ContainerState{Found: true, Running: true, Restarts: int(since / (3 * time.Second))}
		}, talking, time.Hour, domain.ErrDatabaseStartLooping, 10 * time.Second},
		"restarts once and serves": {func(since time.Duration) ContainerState {
			return ContainerState{Found: true, Running: true, Restarts: min(int(since/time.Second), 1)}
		}, talking, time.Minute, nil, 2 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			e := &startingEngine{fakeEngine: newFakeEngine(), state: tc.state, logLines: tc.log}
			err := AwaitStart(context.Background(), e, "db", e.watch(), readyAfter(e, tc.ready))
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if took := e.now.Sub(e.began); took > tc.endedBy {
				t.Fatalf("ended after %s", took)
			}
		})
	}
}

// flakyInspect is an engine whose first inspects fail.
type flakyInspect struct {
	*startingEngine
	failures int
}

func (e *flakyInspect) ContainerState(ctx context.Context, id string) (ContainerState, error) {
	if e.failures > 0 {
		e.failures--
		return ContainerState{}, errors.New("engine hiccup")
	}
	return e.startingEngine.ContainerState(ctx, id)
}

// EXC-1288: an inspect the engine could not answer says nothing about the database; the wait goes on, within
// its total limit.
func TestAwaitStartOutlivesAFailedInspect(t *testing.T) {
	for name, tc := range map[string]struct {
		failures int
		ready    time.Duration
		want     error
	}{"a hiccup": {3, time.Minute, nil}, "never answers": {1 << 30, time.Hour, domain.ErrDatabaseStartTooSlow}} {
		t.Run(name, func(t *testing.T) {
			e := &startingEngine{fakeEngine: newFakeEngine(), state: running, logLines: talking}
			flaky := &flakyInspect{startingEngine: e, failures: tc.failures}
			err := AwaitStart(context.Background(), flaky, "db", e.watch(), readyAfter(e, tc.ready))
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
