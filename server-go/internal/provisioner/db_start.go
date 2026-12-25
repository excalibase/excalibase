package provisioner

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1288: how long a database takes to start depends on the host's disk, so no short limit says it failed.
// A start is waited for while its container runs and writes its log, and ends at once when the container does.

const (
	startStallLimit = 3 * time.Minute
	startTotalLimit = 10 * time.Minute
	startPollEvery  = 500 * time.Millisecond
	// restartsOfALoop is how many restarts during one wait make a loop.
	restartsOfALoop = 2
)

// StartWatch bounds a wait for a database: Poller.Timeout in total, Stall without a new log line.
type StartWatch struct {
	Poller Poller
	Stall  time.Duration
}

func newStartWatch() StartWatch {
	return StartWatch{Poller: NewPoller(startPollEvery, startTotalLimit), Stall: startStallLimit}
}

// logMarker says where a container's log ends; the answer changes when it writes.
type logMarker interface {
	LogMark(ctx context.Context, id string) (string, error)
}

// containerStater is the part of the engine a start is watched through.
type containerStater interface {
	ContainerState(ctx context.Context, id string) (ContainerState, error)
}

// startProgress is what a wait has seen of the container so far.
type startProgress struct {
	restarts int
	mark     string
	moved    time.Time
}

// AwaitStart returns once ready says so. The error is one of domain.DatabaseStartFailures when the database
// is what did not start.
func AwaitStart(ctx context.Context, engine containerStater, container string, watch StartWatch, ready func(context.Context) (bool, error)) error {
	seen := startProgress{restarts: -1}
	var lastProbe error
	err := watch.Poller.WaitUntilReady(ctx, "the database in "+container+" to accept connections", func(ctx context.Context) (bool, error) {
		ok, probeErr := ready(ctx)
		if ok {
			return true, nil
		}
		lastProbe = probeErr
		return false, seen.check(ctx, engine, container, watch)
	})
	if errors.Is(err, ErrWaitTimeout) {
		return errors.Join(domain.ErrDatabaseStartTooSlow, err, lastProbe)
	}
	return err
}

func (s *startProgress) check(ctx context.Context, engine containerStater, container string, watch StartWatch) error {
	// An inspect the engine could not answer says nothing either way; the total limit still holds.
	state, err := engine.ContainerState(ctx, container)
	if err != nil {
		log.Printf("watch the database starting in %s: %v", container, err)
		return nil
	}
	if !state.Found || !state.Running {
		return domain.ErrDatabaseStartExited
	}
	if s.restarts < 0 {
		s.restarts, s.moved = state.Restarts, watch.Poller.now()
	}
	if state.Restarts-s.restarts >= restartsOfALoop {
		return domain.ErrDatabaseStartLooping
	}
	marker, ok := engine.(logMarker)
	if !ok {
		return nil
	}
	// A log that cannot be read says nothing either way; the total limit still holds.
	mark, err := marker.LogMark(ctx, container)
	if err != nil || mark != s.mark {
		s.mark, s.moved = mark, watch.Poller.now()
		return nil
	}
	if watch.Poller.now().Sub(s.moved) >= watch.Stall {
		return domain.ErrDatabaseStartStalled
	}
	return nil
}
