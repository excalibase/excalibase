package service

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// failingBackups are backups whose state cannot be read.
type failingBackups struct {
	dyingBackups
	fail func() error
}

func (b failingBackups) BackupStatus(context.Context, string, string) (string, error) {
	return "", b.fail()
}

// failingServer is a living server whose lease is gone, our database having been away, when its look at the last
// backup fails; meanwhile is what happens in between, once.
func (l *cutLab) failingServer(meanwhile func()) *PauseService {
	d, lost, once := &dyingServer{}, false, sync.Once{}
	s := NewPauseService(PauseServiceConfig{
		Instances: dyingStore{l.files, d}, Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: dyingPauser{d}},
		Backups: failingBackups{dyingBackups{d, l.backups}, func() error {
			lost = true
			once.Do(meanwhile)
			return errors.New("read the project: connection refused")
		}},
		Replication: dyingWatcher{d}, Claimer: losingClaimer{&lost},
	})
	s.OnDeletionDropped(func(context.Context, string) { l.dropped++ })
	return s
}

// pauseFor pauses the project by hand, or as the start of a deletion the customer asked for.
func (l *cutLab) pauseFor(t *testing.T, s *PauseService, reason string) error {
	t.Helper()
	if reason != PauseReasonDeletion {
		return s.Pause(context.Background(), observedPauseProject, reason)
	}
	inst, at := l.row(t), time.Now()
	inst.DeletionScheduledAt = &at
	if err := l.files.Update(inst); err != nil {
		t.Fatal(err)
	}
	return s.PauseForDeletion(context.Background(), observedPauseProject, func(context.Context) error { return nil })
}

func (l *cutLab) requirePausedAndKept(t *testing.T) {
	t.Helper()
	if got := l.row(t); got.Status != string(domain.StatusPaused) || l.dropped != 0 {
		t.Fatalf("the project reads %s %q, its deletion was given up %d times", got.Status, got.FailureReason, l.dropped)
	}
}

// A step that fails without the lease is no failure of the pause: nothing is written, and the next look finishes it.
func TestAFailureWithoutItsLeaseWritesNothing(t *testing.T) {
	for _, reason := range []string{domain.PauseReasonManual, PauseReasonDeletion} {
		t.Run(reason, func(t *testing.T) {
			l := newCutLab(t, "ACTIVE")
			err := l.pauseFor(t, l.failingServer(func() {}), reason)
			if got := l.row(t); !errors.Is(err, errLeaseLost) || got.Status != string(domain.StatusPausing) || got.FailureReason != "" {
				t.Fatalf("err %v, row %s %q", err, got.Status, got.FailureReason)
			}
			l.pass(&dyingServer{}).look(context.Background(), false)
			l.requirePausedAndKept(t)
		})
	}
}

// The same while a second server has taken over and is stopping the database: the first one must not write ACTIVE.
func TestAFailureWithoutItsLeaseLeavesASecondServerAlone(t *testing.T) {
	for _, reason := range []string{domain.PauseReasonManual, PauseReasonDeletion} {
		t.Run(reason, func(t *testing.T) {
			l := newCutLab(t, "ACTIVE")
			stopping, goOn, over := make(chan struct{}), make(chan struct{}), make(chan struct{})
			second := l.pass(&dyingServer{onDo: func(what string) {
				if what == "database off" {
					close(stopping)
					<-goOn
				}
			}})
			err := l.pauseFor(t, l.failingServer(func() {
				go func() { defer close(over); second.look(context.Background(), false) }()
				<-stopping
			}), reason)
			between := l.row(t).Status
			close(goOn)
			<-over
			if !errors.Is(err, errLeaseLost) || between != string(domain.StatusPausing) {
				t.Errorf("err %v, the row read %s beside the second server", err, between)
			}
			l.requirePausedAndKept(t)
		})
	}
}

type keysThatFail struct{ onPurge func() }

func (k keysThatFail) PurgeProject(context.Context, string) (int, error) {
	k.onPurge()
	return 0, errors.New("connection refused")
}

// A teardown whose step and lease go with the same outage goes on at the next look, not at the slow sweep.
func TestATeardownsFailureWithoutItsLeaseIsNotKept(t *testing.T) {
	l, lost := newGoesOnLab(t), false
	l.svc.SetOperationClaimer(losingClaimer{&lost})
	l.svc.SetS3KeyPurger(keysThatFail{func() { lost = true }})
	err := l.svc.DeprovisionWithOptions(context.Background(), graceProject, DeprovisionOptions{})
	if row := l.row(t); !isInterruptedDeletion(row) || !errors.Is(err, errLeaseLost) {
		t.Fatalf("err %v; %s %q: waits for the slow sweep", err, row.Status, row.DeletionError)
	}
}

type slowOnce struct{ asked *int }

func (c slowOnce) Claim(ctx context.Context, _ string, _ ProjectOperation) (func(), bool, error) {
	noteLease(ctx, func(context.Context) bool { *c.asked++; return *c.asked != 1 })
	return func() {}, true, nil
}

// slowOnce is a lease whose first answer comes too late, which counts as "no"; the next one says it is there.
// An answer about the lease that only came late is not a step that failed, neither in a pause nor in a resume.
func TestALateAnswerAboutTheLeaseIsNoFailure(t *testing.T) {
	for _, c := range []struct {
		from, under domain.ProvisioningStage
		before      int // questions answered in time before the late one
		run         func(*PauseService) error
	}{
		{"ACTIVE", domain.StatusPausing, 1, func(s *PauseService) error { return s.Pause(context.Background(), observedPauseProject, "manual") }},
		{domain.StatusPaused, domain.StatusResuming, 1, func(s *PauseService) error { return s.Resume(context.Background(), observedPauseProject) }},
	} {
		t.Run(string(c.under), func(t *testing.T) {
			l, asked := newCutLab(t, c.from), -c.before
			s := l.server(&dyingServer{})
			s.claimer = slowOnce{&asked}
			err := c.run(s)
			if got := l.row(t); !errors.Is(err, errLeaseLost) || got.Status != string(c.under) || got.FailureReason != "" {
				t.Fatalf("err %v; %s %q: what was done is reported as failed", err, got.Status, got.FailureReason)
			}
		})
	}
}

// The apps do not stop and the lease goes in the same outage, while a second server has taken over.
func TestAppsThatDidNotStopWithoutTheLeaseLeaveASecondServerAlone(t *testing.T) {
	l, lost := newCutLab(t, "ACTIVE"), false
	inst, at := l.row(t), time.Now()
	inst.DeletionScheduledAt = &at
	if err := l.files.Update(inst); err != nil {
		t.Fatal(err)
	}
	s := l.server(&dyingServer{})
	s.claimer = losingClaimer{&lost}
	stopping, goOn, over, off := make(chan struct{}), make(chan struct{}), make(chan struct{}), false
	second := l.pass(&dyingServer{onDo: func(what string) {
		if what == "database off" {
			off = true
			close(stopping)
			<-goOn
		}
	}})
	err := s.PauseForDeletion(context.Background(), observedPauseProject, func(context.Context) error {
		lost = true
		go func() { defer close(over); second.look(context.Background(), false) }()
		<-stopping
		return errors.New("list the apps: connection refused")
	})
	close(goOn)
	<-over
	got := l.row(t)
	t.Logf("err %v; %s %q, database off %t, dropped %d", err, got.Status, got.FailureReason, off, l.dropped)
	if got.Status == "ACTIVE" && off {
		t.Error("the project reads ACTIVE, its database is off")
	}
}

type resumeFails struct {
	dyingPauser
	lost *bool
}

func (p resumeFails) Resume(context.Context, string, string) error {
	*p.lost = true
	return errors.New("start the database: connection refused")
}

// A resume whose step and lease go with the same outage writes nothing.
func TestAResumeThatFailsWithoutItsLeaseWritesNothing(t *testing.T) {
	l, lost, d := newCutLab(t, domain.StatusPaused), false, &dyingServer{}
	s := NewPauseService(PauseServiceConfig{Instances: dyingStore{l.files, d}, Replication: dyingWatcher{d}, Claimer: losingClaimer{&lost},
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: resumeFails{dyingPauser{d}, &lost}}})
	err := s.Resume(context.Background(), observedPauseProject)
	if got := l.row(t); !errors.Is(err, errLeaseLost) || got.Status != string(domain.StatusResuming) || got.FailureReason != "" {
		t.Errorf("err %v, row %s %q: waits for the slow sweep", err, got.Status, got.FailureReason)
	}
}

// stopFails is a stop of the database that fails while our database ends the lease.
type stopFails struct {
	dyingPauser
	lost *bool
}

func (p stopFails) Pause(context.Context, string, string) error {
	*p.lost = true
	return errors.New("kube: connection refused")
}

// A stop that fails puts the watcher back only while the lease is held: another server may have stopped it since.
func TestAFailedStopWithoutItsLeaseLeavesTheWatcherAlone(t *testing.T) {
	l, d, lost := newCutLab(t, "ACTIVE"), &dyingServer{}, false
	s := l.server(d)
	s.claimer = losingClaimer{&lost}
	s.pausers = map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: stopFails{dyingPauser{d}, &lost}}
	if err := s.Pause(context.Background(), observedPauseProject, domain.PauseReasonManual); !errors.Is(err, errLeaseLost) {
		t.Fatal(err)
	}
	if slices.Contains(d.did, "watcher on") {
		t.Fatalf("it started the watcher: %v", d.did)
	}
}

// A retry whose lease is gone before it begins is not counted as a try.
func TestARetryWithoutItsLeaseIsNotCounted(t *testing.T) {
	l, lost, counted := newCutLab(t, domain.StatusPausing), true, 0
	s := l.server(&dyingServer{})
	s.claimer = losingClaimer{&lost}
	err := s.PauseStuck(context.Background(), observedPauseProject, domain.PauseReasonManual, func() error { counted++; return nil })
	if !errors.Is(err, errLeaseLost) || counted != 0 {
		t.Fatalf("err %v, counted %d times", err, counted)
	}
}
