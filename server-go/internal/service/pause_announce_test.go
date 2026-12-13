package service

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// standingRecorder records the projects announced and the status the row had
// when each announcement went out.
type standingRecorder struct {
	mu       sync.Mutex
	projects []string
	statuses []string
	read     func() string
	err      error
}

func (r *standingRecorder) AnnounceSuspensionChange(_ context.Context, projectID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.projects = append(r.projects, projectID)
	if r.read != nil {
		r.statuses = append(r.statuses, r.read())
	}
	return r.err
}

func (r *standingRecorder) announced() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.projects...)
}

func announcingPause(t *testing.T) (*observedPauseFixture, *standingRecorder) {
	t.Helper()
	f := newObservedPause(t)
	rec := &standingRecorder{read: func() string { return f.reload(t).Status }}
	f.svc.SetStandingAnnouncer(rec)
	return f, rec
}

func TestPauseTellsTheEngineOnceTheProjectIsPaused(t *testing.T) {
	f, rec := announcingPause(t)

	if err := f.pause(t); err != nil {
		t.Fatalf("pause: %v", err)
	}

	if got := rec.announced(); len(got) != 1 || got[0] != observedPauseProject {
		t.Fatalf("announced = %v, want exactly [%s]", got, observedPauseProject)
	}
	if rec.statuses[0] != string(domain.StatusPaused) {
		t.Fatalf("announced while %s, want after PAUSED is recorded", rec.statuses[0])
	}
}

func TestPauseThatFailsAnnouncesNothing(t *testing.T) {
	f, rec := announcingPause(t)
	f.pauser.pauseErr = errors.New("workload will not stop")

	if err := f.pause(t); err == nil {
		t.Fatal("pause succeeded, want the workload failure")
	}

	if got := rec.announced(); len(got) != 0 {
		t.Fatalf("announced %v for a project still running", got)
	}
}

func TestPauseStaysPausedWhenTheAnnouncementFails(t *testing.T) {
	f, rec := announcingPause(t)
	rec.err = errors.New("not announced yet, retrying in the background")

	if err := f.pause(t); err != nil {
		t.Fatalf("pause: %v", err)
	}

	if status := f.reload(t).Status; status != string(domain.StatusPaused) {
		t.Fatalf("status = %s, want PAUSED", status)
	}
}

func TestPauseWithoutAnAnnouncerStillPauses(t *testing.T) {
	f := newObservedPause(t)

	if err := f.pause(t); err != nil {
		t.Fatalf("pause: %v", err)
	}
}
