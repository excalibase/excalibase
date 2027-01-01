package dockerapps

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// fakeProbe is how the app's port answers in the fake engine.
type fakeProbe struct {
	// probeOK decides an exec of the probe; nil passes every probe.
	probeOK func(c *fakeContainer) bool
	// probeExit is the exit code of a probe that does not pass; 0 is 1.
	probeExit int
	// exposed is the EXPOSE list of the test image.
	exposed map[string]struct{}
}

// stuckEngine is the fake engine with checks that do not end, or cannot be made.
type stuckEngine struct {
	*fakeEngine
	// probeHangs leaves a probe running, listHangs the list of containers, until the caller gives up.
	probeHangs, listHangs atomic.Bool
	// execFails refuses every exec.
	execFails atomic.Bool
}

func (e *stuckEngine) ContainerList(ctx context.Context, options container.ListOptions) ([]container.Summary, error) {
	if e.listHangs.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return e.fakeEngine.ContainerList(ctx, options)
}

func (e *stuckEngine) ContainerExecCreate(ctx context.Context, id string, options container.ExecOptions) (container.ExecCreateResponse, error) {
	if e.execFails.Load() {
		return container.ExecCreateResponse{}, errEngineDown
	}
	return e.fakeEngine.ContainerExecCreate(ctx, id, options)
}

func (e *stuckEngine) ContainerExecInspect(ctx context.Context, execID string) (container.ExecInspect, error) {
	inspect, err := e.fakeEngine.ContainerExecInspect(ctx, execID)
	inspect.Running = inspect.Running || e.probeHangs.Load()
	return inspect, err
}

var errEngineDown = errors.New("the engine does not answer")

// justStarted is the time of the container's latest start, when a test sets one.
type justStarted struct{ started time.Time }

func (s justStarted) or(usual string) string {
	if s.started.IsZero() {
		return usual
	}
	return s.started.Format(time.RFC3339Nano)
}

// EXC-1593: on a single host too, an app that runs and does not answer on its port is told so, with the image's ports.
func TestRollout_TellsThatNothingAnswersOnThePort(t *testing.T) {
	for name, tt := range map[string]struct {
		exit    int
		started time.Duration
		want    bool
	}{
		"refused for a minute":        {exit: probeRefused, started: time.Minute, want: true},
		"refused, but just started":   {exit: probeRefused, started: time.Second},
		"another answer or no answer": {exit: 1, started: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := silentApp(t, tt.exit, tt.started)
				told, err := h.watchedRollout(50 * time.Millisecond)
				var silent *k8s.PortSilentError
				if !errors.Is(err, k8s.ErrAppRollout) || errors.As(err, &silent) != tt.want || slices.Equal(told, []int32{8080}) != tt.want {
					t.Errorf("told %v, err = %v", told, err)
				}
			})
		})
	}
}

// EXC-1593: what was seen of the port stands until the engine says something new about it, so the limit of a deploy
// that falls into a check does not take the reason away. A port that answers takes it back at the next check.
func TestRollout_KeepsWhatWasSeenOfThePortUntilItIsReadAgain(t *testing.T) {
	const limit = 5 * time.Minute
	for name, tt := range map[string]struct {
		// change is on from one time of the wait to the other, or to its end.
		change   func(e *stuckEngine, on bool)
		from, to time.Duration
		answered bool
	}{
		"the limit falls into a check": {from: limit - 3*time.Second,
			change: func(e *stuckEngine, on bool) { e.probeHangs.Store(on) }},
		"the limit falls into the list of containers": {from: limit - 3*time.Second,
			change: func(e *stuckEngine, on bool) { e.listHangs.Store(on) }},
		"a check cannot be run for a while": {from: time.Minute, to: 70 * time.Second,
			change: func(e *stuckEngine, on bool) { e.execFails.Store(on) }},
		"a check does not end for a while": {from: time.Minute, to: 90 * time.Second,
			change: func(e *stuckEngine, on bool) { e.probeHangs.Store(on) }},
		"the container cannot be read for a while": {from: time.Minute, to: 70 * time.Second,
			change: func(e *stuckEngine, on bool) { e.inspectErr = map[bool]error{true: errEngineDown}[on] }},
		"the image cannot be read at first": {from: 0, to: 30 * time.Second,
			change: func(e *stuckEngine, on bool) { e.failImageInspect = on }},
		"the port answers": {from: time.Minute, answered: true,
			change: func(e *stuckEngine, on bool) { e.probeOK = func(*fakeContainer) bool { return on } }},
		"the port answers with an error": {from: time.Minute, answered: true,
			change: func(e *stuckEngine, on bool) { e.probeExit = map[bool]int{true: 1, false: probeRefused}[on] }},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := silentApp(t, probeRefused, 0)
				h.rt.opts.PollInterval, h.rt.opts.MinReady = 2*time.Second, limit
				engine := &stuckEngine{fakeEngine: h.engine}
				h.rt.engine = engine
				set := func(on bool) {
					h.engine.mu.Lock()
					defer h.engine.mu.Unlock()
					tt.change(engine, on)
				}
				go func() {
					time.Sleep(tt.from)
					set(true)
					if tt.to > 0 {
						time.Sleep(tt.to - tt.from)
						set(false)
					}
				}()
				synctest.Wait()
				told, err := h.watchedRollout(limit)
				want := []int32{8080}
				if tt.answered {
					want = []int32{8080, 0}
				}
				var silent *k8s.PortSilentError
				if !errors.Is(err, k8s.ErrAppRollout) || errors.As(err, &silent) == tt.answered || !slices.Equal(told, want) {
					t.Errorf("told %v, want %v, err = %v", told, want, err)
				}
			})
		})
	}
}

// silentApp is an app deployed as dep-1 that started a while ago, and whose check ends with exit.
func silentApp(t *testing.T, exit int, started time.Duration) *harness {
	h := newHarness(t, nil)
	h.engine.exposed = map[string]struct{}{"80/tcp": {}}
	h.engine.probeOK, h.engine.probeExit = func(*fakeContainer) bool { return false }, exit
	h.deploy(freeApp(), "dep-1")
	h.engine.appContainers("app-01")[0].started = time.Now().Add(-started)
	return h
}

// watchedRollout waits for dep-1 and answers every port that was told meanwhile.
func (h *harness) watchedRollout(limit time.Duration) (told []int32, err error) {
	ctx := k8s.OnPortSilent(context.Background(), nil, func(port int32, imagePorts []int32) {
		if !slices.Equal(imagePorts, []int32{80}) {
			h.t.Errorf("the image's ports are %v", imagePorts)
		}
		told = append(told, port)
	})
	err = h.rt.WaitForAppRollout(ctx, testDB, "app-web", "dep-1", limit)
	return told, err
}
