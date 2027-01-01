package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// fullPlaces leaves no place for a pause or resume until the returned func runs.
func fullPlaces(t *testing.T, s *PauseService) func() {
	t.Helper()
	s.SetLeaseConns(3)
	leave, err := s.places.take(context.Background(), "another")
	if err != nil {
		t.Fatal(err)
	}
	return leave
}

func looksTwice(l *goesOnLab) {
	w := NewInterruptedWork(l.store, l.pauses, l.pauses, l.svc)
	w.now = func() time.Time { return time.Now().Add(20 * time.Second) }
	w.RunOnce(context.Background()) // the stop, or the start
	w.RunOnce(context.Background()) // then what waited for it
}

// A deletion asked in Studio that finds no place is written down, and the pass pauses and schedules it.
func TestAStudioDeletionLeftToThePassIsScheduled(t *testing.T) {
	shortPoolWait(t, 600*time.Millisecond)
	l := newGoesOnLab(t)
	leave := fullPlaces(t, l.pauses)
	if _, err := l.svc.ScheduleDeletionInBackground(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := l.row(t); got.Status != string(domain.StatusPausing) || got.PauseReason != PauseReasonDeletion {
		t.Fatalf("left to the pass as %s %q", got.Status, got.PauseReason)
	}
	leave()
	looksTwice(l)
	if got := l.row(t); got.Status != string(domain.StatusPendingDeletion) {
		t.Errorf("reads %s %q, deletion recorded %t", got.Status, got.PauseReason, got.DeletionScheduledAt != nil)
	}
}

// A resume that takes a deletion back and is left to the pass still brings the project's services back.
func TestAResumeLeftToThePassStillDropsTheDeletion(t *testing.T) {
	shortPoolWait(t, 600*time.Millisecond)
	l := newGoesOnLab(t)
	inst, asked := l.row(t), time.Now().Add(time.Hour)
	inst.Status, inst.PauseReason, inst.DeletionScheduledAt = "PAUSED", PauseReasonDeletion, &asked
	if err := l.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	dropped := 0
	l.pauses.OnDeletionDropped(func(context.Context, string) { dropped++ })
	leave := fullPlaces(t, l.pauses)
	if started, err := l.pauses.StartResume(context.Background(), graceProject, nil); !started || err != nil {
		t.Fatal(started, err)
	}
	if got := l.row(t); got.Status != string(domain.StatusResuming) || dropped != 0 {
		t.Fatalf("left to the pass as %s, dropped %d times", got.Status, dropped)
	}
	leave()
	looksTwice(l)
	if got := l.row(t); got.Status != "ACTIVE" || got.DeletionScheduledAt != nil || dropped != 1 {
		t.Errorf("reads %s, deletion recorded %t, dropped %d times", got.Status, got.DeletionScheduledAt != nil, dropped)
	}
}

// The opposite order, given while the first one is left to the pass, is told that the project is busy: answered with
// "nothing to do", the first one would still run and leave the project as nobody asked last.
func TestAnOrderOppositeToOneLeftToThePassIsToldBusy(t *testing.T) {
	shortPoolWait(t, 150*time.Millisecond)
	bg := context.Background()
	studioPause := func(s *PauseService) (bool, error) { return s.StartPause(bg, "b", domain.PauseReasonManual, nil) }
	studioResume := func(s *PauseService) (bool, error) { return s.StartResume(bg, "b", nil) }
	apiPause := func(s *PauseService) (bool, error) { return false, s.Pause(bg, "b", domain.PauseReasonManual) }
	apiResume := func(s *PauseService) (bool, error) { return false, s.Resume(bg, "b") }
	for name, c := range map[string]struct {
		from, ends    string
		first, second func(*PauseService) (bool, error)
	}{
		"a pause, then Studio's resume": {"ACTIVE", "PAUSED", studioPause, studioResume},
		"a pause, then the API's":       {"ACTIVE", "PAUSED", studioPause, apiResume},
		"a resume, then Studio's pause": {"PAUSED", "ACTIVE", studioResume, studioPause},
		"a resume, then the API's":      {"PAUSED", "ACTIVE", studioResume, apiPause},
	} {
		t.Run(name, func(t *testing.T) {
			p := &slowPauser{}
			svc, store := pauseBesideService(t, nil, p, nil)
			addProject(t, store, "", "b", "two", c.from)
			p.up["b"] = c.from == "ACTIVE"
			leave := fullPlaces(t, svc)
			if started, err := c.first(svc); !started || err != nil {
				t.Fatal(started, err)
			}
			leave()
			if started, err := c.second(svc); started || !errors.Is(err, ErrProjectOperationRunning) {
				t.Errorf("answered started %t, %v; want the project busy", started, err)
			}
			w := NewInterruptedWork(store, svc, svc, nil)
			w.now = func() time.Time { return time.Now().Add(20 * time.Second) }
			w.RunOnce(bg)
			if got := projectState(store, "b"); got != c.ends || p.isUp("b") != (c.ends == "ACTIVE") {
				t.Errorf("reads %s with the database up %t, want the first order's %s", got, p.isUp("b"), c.ends)
			}
		})
	}
}

type slotsThatDropTheLease struct{ lost *bool }

func (s slotsThatDropTheLease) GetClusterCapacity(context.Context) (k8s.ClusterCapacity, error) {
	*s.lost = true
	return k8s.ClusterCapacity{}, nil
}

// A resume whose lease goes while it looks for pod room is not counted against the resumes after it.
func TestAResumeThatLosesItsLeaseKeepsNoPodRoom(t *testing.T) {
	lost := false
	svc, store := pauseBesideService(t, losingClaimer{&lost}, &slowPauser{}, nil)
	addProject(t, store, "", "b", "two", "PAUSED")
	svc.SetPodSlots(slotsThatDropTheLease{&lost}, nil)
	if err := svc.Resume(context.Background(), "b"); err == nil {
		t.Fatal("resumed without its lease")
	}
	now, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := svc.roomLock(now, roomLockKey); err != nil || projectState(store, "b") != "PAUSED" {
		t.Errorf("the room is still locked (%v), reads %s", err, projectState(store, "b"))
	}
}
