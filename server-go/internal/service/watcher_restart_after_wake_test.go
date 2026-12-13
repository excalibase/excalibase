package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type watcherRestartWorld struct {
	busyFor   int
	holdErr   error
	held      int
	released  int
	restarted []string
}

func (w *watcherRestartWorld) hold(_ context.Context, projectID string) (*domain.DatabaseInstance, func(), error) {
	w.held++
	if w.busyFor > 0 {
		w.busyFor--
		return nil, nil, ErrProjectOperationRunning
	}
	if w.holdErr != nil {
		return nil, nil, w.holdErr
	}
	return &domain.DatabaseInstance{ProjectID: projectID}, func() { w.released++ }, nil
}

func (w *watcherRestartWorld) restart(_ context.Context, inst *domain.DatabaseInstance) error {
	w.restarted = append(w.restarted, inst.ProjectID)
	return nil
}

func (w *watcherRestartWorld) restarter() func(context.Context, string) error {
	return WatcherRestartAfterWake(w.hold, w.restart, 50*time.Millisecond, time.Millisecond)
}

// A wake restarts the watchers under the project's lease, like a resume does.
func TestWatcherRestartAfterWake_RestartsUnderTheProjectLease(t *testing.T) {
	w := &watcherRestartWorld{}
	if err := w.restarter()(context.Background(), "p1"); err != nil {
		t.Fatal(err)
	}
	if len(w.restarted) != 1 || w.restarted[0] != "p1" || w.released != 1 {
		t.Fatalf("restarted %v, released %d", w.restarted, w.released)
	}
}

// Another operation on the project (a role reconcile, say) is waited out.
func TestWatcherRestartAfterWake_WaitsOutABusyProject(t *testing.T) {
	w := &watcherRestartWorld{busyFor: 3}
	if err := w.restarter()(context.Background(), "p1"); err != nil {
		t.Fatal(err)
	}
	if w.held != 4 || len(w.restarted) != 1 {
		t.Fatalf("held %d times, restarted %v", w.held, w.restarted)
	}
}

func TestWatcherRestartAfterWake_GivesUpOnAProjectBusyTooLong(t *testing.T) {
	w := &watcherRestartWorld{busyFor: 1 << 20}
	err := w.restarter()(context.Background(), "p1")
	if !errors.Is(err, ErrProjectOperationRunning) || len(w.restarted) != 0 {
		t.Fatalf("got %v, restarted %v", err, w.restarted)
	}
}

// A project that is not ACTIVE (its owner paused it meanwhile) is not retried
// and gets no watcher back.
func TestWatcherRestartAfterWake_LeavesAProjectThatIsNotActive(t *testing.T) {
	notActive := errors.New("project p1 is PAUSING")
	w := &watcherRestartWorld{holdErr: notActive}
	err := w.restarter()(context.Background(), "p1")
	if !errors.Is(err, notActive) || w.held != 1 || len(w.restarted) != 0 {
		t.Fatalf("got %v, held %d, restarted %v", err, w.held, w.restarted)
	}
}
