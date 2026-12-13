package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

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

func pausedFixture(t *testing.T) (*observedPauseFixture, *standingRecorder) {
	t.Helper()
	f, rec := announcingPause(t)
	if err := f.pause(t); err != nil {
		t.Fatalf("pause: %v", err)
	}
	rec.mu.Lock()
	rec.projects, rec.statuses = nil, nil
	rec.mu.Unlock()
	return f, rec
}

func TestResumeTellsTheEngineOnceTheProjectIsActive(t *testing.T) {
	f, rec := pausedFixture(t)

	if err := f.svc.Resume(context.Background(), observedPauseProject); err != nil {
		t.Fatalf("resume: %v", err)
	}

	if got := rec.announced(); len(got) != 1 || got[0] != observedPauseProject {
		t.Fatalf("announced = %v, want exactly [%s]", got, observedPauseProject)
	}
	if rec.statuses[0] != string(domain.StatusActive) {
		t.Fatalf("announced while %s, want after ACTIVE is recorded", rec.statuses[0])
	}
}

func TestResumeThatFailsAnnouncesNothing(t *testing.T) {
	f, rec := pausedFixture(t)
	f.pauser.resumeErr = errors.New("pods never ready")

	if err := f.svc.Resume(context.Background(), observedPauseProject); err == nil {
		t.Fatal("resume succeeded, want the failure")
	}

	if got := rec.announced(); len(got) != 0 {
		t.Fatalf("announced %v for a project that did not come back", got)
	}
}

func TestResumeStaysActiveWhenTheAnnouncementFails(t *testing.T) {
	f, rec := pausedFixture(t)
	rec.err = errors.New("bus down")

	if err := f.svc.Resume(context.Background(), observedPauseProject); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if status := f.reload(t).Status; status != string(domain.StatusActive) {
		t.Fatalf("status = %s, want ACTIVE", status)
	}
}

func TestCatchUpAnnouncesProjectsPausedWithinTheWindowOnly(t *testing.T) {
	f, rec := pausedFixture(t)
	other := &domain.DatabaseInstance{ProjectID: "old-paused", OrgID: "org", Namespace: "ns-old", DeploymentMode: domain.ModeK8s,
		Status: "PAUSED", UpdatedAt: &domain.FlexTime{Time: time.Now().Add(-3 * time.Hour)}}
	active := &domain.DatabaseInstance{ProjectID: "running", OrgID: "org", Namespace: "ns-run", DeploymentMode: domain.ModeK8s,
		Status: "ACTIVE", UpdatedAt: &domain.FlexTime{Time: time.Now()}}
	for _, inst := range []*domain.DatabaseInstance{other, active} {
		if err := f.store.Create(inst); err != nil {
			t.Fatalf("seed: %v", err)
		}
		inst.UpdatedAt = &domain.FlexTime{Time: inst.UpdatedAt.Time}
		if err := f.store.Update(inst); err != nil {
			t.Fatalf("seed update: %v", err)
		}
	}

	if err := f.svc.AnnounceRecent(context.Background(), time.Hour); err != nil {
		t.Fatalf("catch-up: %v", err)
	}

	got := rec.announced()
	if len(got) != 1 || got[0] != observedPauseProject {
		t.Fatalf("announced = %v, want only the project paused within the hour", got)
	}
}

func TestCatchUpReportsAnAnnouncementThatFailed(t *testing.T) {
	f, rec := pausedFixture(t)
	rec.err = errors.New("bus down")

	if err := f.svc.AnnounceRecent(context.Background(), time.Hour); err == nil {
		t.Fatal("catch-up hid a failed announcement")
	}
}
