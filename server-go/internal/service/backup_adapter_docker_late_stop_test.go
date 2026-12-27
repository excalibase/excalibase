package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1284: an edit of pg_hba.conf that the platform stops waiting for still happens, whenever the database gets
// to it. A closing edit that lands after the reopening shuts a project that reads as in service.

// stalledHBA is a database whose closing edit stands still until released. As with a real exec, a caller that
// gives up does not take the script with it.
type stalledHBA struct {
	*fakeDockerClientForAdapter
	release chan struct{}
	landed  chan struct{}
	mu      sync.Mutex
	closed  bool
}

func newStalledHBA() *stalledHBA {
	return &stalledHBA{fakeDockerClientForAdapter: &fakeDockerClientForAdapter{}, release: make(chan struct{}), landed: make(chan struct{})}
}

func (s *stalledHBA) ContainerState(context.Context, string) (provisioner.ContainerState, error) {
	return provisioner.ContainerState{ID: "c1", Found: true, Running: true}, nil
}

func (s *stalledHBA) set(closed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = closed
}

func (s *stalledHBA) shut() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *stalledHBA) ExecInContainerStdin(ctx context.Context, _ string, _ []string, script string) (string, error) {
	switch {
	case strings.Contains(script, addRejectEdit):
		go func() { <-s.release; s.set(true); close(s.landed) }()
		select {
		case <-s.landed:
			return "", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	case script == reopenHBASQL:
		s.set(false)
	case script == hbaOpenSQL:
		if s.shut() {
			return "f", nil
		}
		return "t", nil
	}
	return "0", nil
}

func stoppedHalfway(t *testing.T) (*DockerBackupAdapter, *stalledHBA, *domain.DatabaseInstance) {
	t.Helper()
	adapter, _, _, _, _ := setupDockerAdapter(t)
	db := newStalledHBA()
	adapter.SetDockerClient(db)
	inst := &domain.DatabaseInstance{ProjectID: "p1", Namespace: "c1"}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := adapter.StopWrites(ctx, inst); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNothingClosed) {
		t.Fatalf("StopWrites = %v", err)
	}
	return adapter, db, inst
}

func resumeWithin(adapter *DockerBackupAdapter, inst *domain.DatabaseInstance, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	return adapter.ResumeWrites(ctx, inst)
}

func TestTheReopeningWaitsForTheClosingEditToEnd(t *testing.T) {
	adapter, db, inst := stoppedHalfway(t)
	time.AfterFunc(200*time.Millisecond, func() { close(db.release) })
	if err := resumeWithin(adapter, inst, 5*time.Second); err != nil {
		t.Fatalf("ResumeWrites = %v", err)
	}
	<-db.landed
	if db.shut() {
		t.Error("the closing edit landed after the database was said to be open")
	}
}

// The database reads as open while the closing edit is still to come: that proves nothing.
func TestAReopeningIsNotSaidToHaveWorkedWhileTheClosingEditStillRuns(t *testing.T) {
	adapter, db, inst := stoppedHalfway(t)
	if err := resumeWithin(adapter, inst, 200*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("ResumeWrites = %v", err)
	}
	// Another project's database is not held by it.
	other := &domain.DatabaseInstance{ProjectID: "p2", Namespace: "c2"}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	healthy := newStalledHBA()
	close(healthy.release)
	if err := adapter.editHBA(ctx, other.Namespace, containerSQL(healthy, other.Namespace), reopenHBASQL); err != nil {
		t.Errorf("another database's edit: %v", err)
	}
	// Once the database gets to it, or its container goes, the next try opens it.
	close(db.release)
	<-db.landed
	if err := resumeWithin(adapter, inst, 5*time.Second); err != nil || db.shut() {
		t.Errorf("ResumeWrites = %v, closed %v", err, db.shut())
	}
}
