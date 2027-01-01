package service

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// dyingServer ends its goroutine at the n-th thing it does outside, as a killed server
// does: its lease goes, its row stays.
type dyingServer struct {
	dieAt int // 0 = never
	onDo  func(string)
	did   []string
}

func (d *dyingServer) do(what string) {
	d.did = append(d.did, what)
	if d.onDo != nil {
		d.onDo(what)
	}
	if d.dieAt == len(d.did) {
		runtime.Goexit()
	}
}

type dyingPauser struct{ *dyingServer }

func (p dyingPauser) StopReplication(context.Context, string, string) error {
	p.do("watcher off")
	return nil
}
func (p dyingPauser) Pause(context.Context, string, string) error  { p.do("database off"); return nil }
func (p dyingPauser) Resume(context.Context, string, string) error { p.do("database on"); return nil }
func (p dyingPauser) WorkloadStopped(context.Context, string, string) (bool, error) {
	return false, nil
}

type dyingBackups struct {
	*dyingServer
	*scriptedBackups
}

func (b dyingBackups) TriggerManualBackup(ctx context.Context, id string) (map[string]interface{}, error) {
	b.do("backup asked")
	return b.scriptedBackups.TriggerManualBackup(ctx, id)
}

func (b dyingBackups) BackupStatus(ctx context.Context, id, backup string) (string, error) {
	b.do("backup looked at")
	return backupStatusCompleted, nil
}

type dyingWatcher struct{ *dyingServer }

func (w dyingWatcher) RestartReplication(context.Context, *domain.DatabaseInstance) error {
	w.do("watcher on")
	return nil
}

// dyingStore ends the server right after the n-th write of the row.
type dyingStore struct {
	storage.InstanceStore
	*dyingServer
}

func (s dyingStore) Update(inst *domain.DatabaseInstance) error {
	err := s.InstanceStore.Update(inst)
	s.do("saved " + inst.Status)
	return err
}

func (s dyingStore) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	err := s.InstanceStore.UpdateIfStatus(inst, expected)
	s.do("saved " + inst.Status)
	return err
}

type cutLab struct {
	files   *storage.FileSystemStore
	claimer ProjectOperationClaimer
	dropped int
	backups *scriptedBackups
}

func newCutLab(t *testing.T, status domain.ProvisioningStage) *cutLab {
	t.Helper()
	f := newObservedPause(t)
	f.setStatus(t, status)
	return &cutLab{files: f.store, claimer: newInProcessOperationClaimer(), backups: &scriptedBackups{configured: true}}
}

// server is one server's pause service over the shared row and lease.
func (l *cutLab) server(d *dyingServer) *PauseService {
	s := NewPauseService(PauseServiceConfig{
		Instances: dyingStore{l.files, d}, Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: dyingPauser{d}},
		Backups: dyingBackups{d, l.backups}, Replication: dyingWatcher{d}, Claimer: l.claimer,
	})
	s.OnDeletionDropped(func(context.Context, string) { l.dropped++ })
	return s
}

func (l *cutLab) row(t *testing.T) *domain.DatabaseInstance {
	t.Helper()
	inst, err := l.files.FindByProjectID(observedPauseProject)
	if err != nil || inst == nil {
		t.Fatal(err)
	}
	return inst
}

// pass is another server that looks once, 20 s after the first one stopped.
func (l *cutLab) pass(d *dyingServer) *InterruptedWork {
	s := l.server(d)
	w := NewInterruptedWork(l.files, s, s, nil)
	w.now = func() time.Time { return time.Now().Add(20 * time.Second) }
	return w
}

// dies runs a server until it stops; the database then ends its session, and with it every lease it held.
func (l *cutLab) dies(run func()) {
	done := make(chan struct{})
	go func() { defer close(done); run() }()
	<-done
	l.claimer = newInProcessOperationClaimer()
}

// The server stops at every thing a pause and a resume do, the steps being read from an undisturbed run: a step
// added later is cut too. Another server ends it at its first look.
func TestAServerThatStopsAtAnyStepLeavesNothingHalfDone(t *testing.T) {
	for _, kind := range []struct {
		name        string
		from, until domain.ProvisioningStage
		run         func(*PauseService) error
	}{
		{"pause", "ACTIVE", domain.StatusPaused, func(s *PauseService) error { return s.Pause(context.Background(), observedPauseProject, "manual") }},
		{"resume", domain.StatusPaused, "ACTIVE", func(s *PauseService) error { return s.Resume(context.Background(), observedPauseProject) }},
	} {
		whole := &dyingServer{}
		if err := kind.run(newCutLab(t, kind.from).server(whole)); err != nil {
			t.Fatal(err)
		}
		if len(whole.did) < 4 {
			t.Fatalf("%s did only %v", kind.name, whole.did)
		}
		for at := 1; at <= len(whole.did); at++ {
			t.Run(fmt.Sprintf("%s/%d %s", kind.name, at, whole.did[at-1]), func(t *testing.T) {
				l := newCutLab(t, kind.from)
				l.dies(func() { _ = kind.run(l.server(&dyingServer{dieAt: at})) })
				l.pass(&dyingServer{}).RunOnce(context.Background())
				if got := l.row(t); got.Status != string(kind.until) || got.PauseAttempts != 0 {
					t.Fatalf("after a stop at %q the project is %s, %d tries", whole.did[at-1], got.Status, got.PauseAttempts)
				}
			})
		}
	}
}

// A run that is alive is not interrupted: the lease says so, and it is not counted as a try.
func TestAPauseThatRunsIsLeftAlone(t *testing.T) {
	l := newCutLab(t, domain.StatusPausing)
	release, _, _ := l.claimer.Claim(context.Background(), observedPauseProject, OperationPause)
	d := &dyingServer{}
	w := l.pass(d)
	w.RunOnce(context.Background())
	if len(d.did) != 0 || l.row(t).PauseAttempts != 0 {
		t.Fatalf("did %v, %d tries", d.did, l.row(t).PauseAttempts)
	}
	release()
	w.RunOnce(context.Background())
	if got := l.row(t).Status; got != string(domain.StatusPaused) {
		t.Fatalf("still %s once nobody is at it", got)
	}
}

// What failed or was left to the customer is the slower sweep's; a row written a moment ago is its writer's.
func TestWhatFailedIsNotTakenForInterrupted(t *testing.T) {
	for name, change := range map[string]func(*domain.DatabaseInstance){
		"failed":               func(i *domain.DatabaseInstance) { i.FailureReason = "no" },
		"left to the customer": func(i *domain.DatabaseInstance) { i.PauseReason = pauseReasonLeftToCustomer },
		"three times":          func(i *domain.DatabaseInstance) { i.PauseAttempts = interruptedTries },
		"written just now": func(i *domain.DatabaseInstance) {
			i.UpdatedAt = &domain.FlexTime{Time: time.Now().Add(15 * time.Second)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newCutLab(t, domain.StatusPausing)
			inst := l.row(t)
			change(inst)
			if err := l.files.Update(inst); err != nil {
				t.Fatal(err)
			}
			d := &dyingServer{}
			l.pass(d).RunOnce(context.Background())
			if len(d.did) != 0 {
				t.Fatalf("did %v", d.did)
			}
		})
	}
}

// Work that stops every server that takes it is tried three times, not for ever.
func TestAPauseThatStopsEveryServerIsTriedThreeTimes(t *testing.T) {
	l := newCutLab(t, domain.StatusPausing)
	tries := 0
	for range 10 {
		d := &dyingServer{dieAt: 1}
		w := l.pass(d)
		// The servers follow one another a minute apart.
		w.now = func() time.Time { return time.Now().Add(time.Duration(tries+1) * time.Minute) }
		l.dies(func() { w.RunOnce(context.Background()) })
		if len(d.did) > 0 {
			tries++
		}
	}
	if tries != interruptedTries {
		t.Fatalf("%d servers stopped, want %d", tries, interruptedTries)
	}
}

// A resume that takes a deletion back starts the apps again; a server that stops in between must not lose that.
func TestAnInterruptedResumeOfADeletionStillBringsTheAppsBack(t *testing.T) {
	for at := 1; at <= 2; at++ {
		l := newCutLab(t, domain.StatusPaused)
		inst, asked := l.row(t), time.Now()
		inst.PauseReason, inst.DeletionScheduledAt = PauseReasonDeletion, &asked
		if err := l.files.Update(inst); err != nil {
			t.Fatal(err)
		}
		l.dies(func() { _ = l.server(&dyingServer{dieAt: at}).Resume(context.Background(), observedPauseProject) })
		l.pass(&dyingServer{}).RunOnce(context.Background())
		if got := l.row(t); got.Status != "ACTIVE" || got.PauseReason != "" || l.dropped != 1 {
			t.Fatalf("cut at %d: %s, reason %q, apps and sites told %d times", at, got.Status, got.PauseReason, l.dropped)
		}
	}
}

// The deletion before the 7 days: its stop is cut at every step, and the project is scheduled all the same.
func TestADeletionCutAtAnyStepIsScheduled(t *testing.T) {
	steps := []string{"backup asked", "database off", "scheduled"}
	for i, step := range steps {
		t.Run(step, func(t *testing.T) {
			l := newGoesOnLab(t)
			status, at := domain.StatusPausing, time.Now().Add(-time.Minute)
			if i == 2 {
				status = domain.StatusPaused
			}
			inst := l.row(t)
			inst.Status, inst.PauseReason, inst.DeletionScheduledAt = string(status), PauseReasonDeletion, &at
			if err := l.store.Update(inst); err != nil {
				t.Fatal(err)
			}
			w := NewInterruptedWork(l.store, l.pauses, l.pauses, l.svc)
			w.now = func() time.Time { return time.Now().Add(20 * time.Second) }
			w.RunOnce(context.Background())
			l.requireScheduled(t, false)
		})
	}
}

// newStoppingGoesOnLab is that lab with apps to stop.
func newStoppingGoesOnLab(t *testing.T) *goesOnLab {
	t.Helper()
	l := newGoesOnLab(t)
	l.svc.SetProjectWorkloadStopper(&recordingStopper{pauser: &stoppingPauser{}})
	return l
}

func (l *goesOnLab) runSteps(t *testing.T, steps []deletionStep) {
	t.Helper()
	for _, step := range steps {
		if err := step.run(context.Background(), l.row(t)); err != nil {
			t.Fatal(err)
		}
	}
}

// A teardown is cut at each of its steps; another server removes the project within the first look.
func TestATeardownCutAtAnyStepIsFinished(t *testing.T) {
	steps := newStoppingGoesOnLab(t).svc.deletionSteps(true)
	if len(steps) < 4 || steps[0].name != domain.DeletionStepStopWorkloads {
		t.Fatalf("steps %v, want the stop of the apps and what follows it", stepNames(steps))
	}
	for i := range steps {
		t.Run(steps[i].name, func(t *testing.T) {
			l := newStoppingGoesOnLab(t)
			yes := true
			if _, err := l.svc.beginDeletionOf(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &yes}); err != nil {
				t.Fatal(err)
			}
			l.runSteps(t, l.svc.deletionSteps(true)[:i])
			w := NewInterruptedWork(l.store, l.pauses, l.pauses, l.svc)
			w.now = func() time.Time { return time.Now().Add(20 * time.Second) }
			w.RunOnce(context.Background())
			if inst, _ := l.store.FindByProjectID(graceProject); inst != nil {
				t.Fatalf("still there: %s at %q: %s", inst.Status, inst.DeletionStep, inst.DeletionError)
			}
		})
	}
}

// dyingStopper ends its server inside the first stop; the stop of the server that goes on answers with err.
type dyingStopper struct {
	recordingStopper
	err error
}

func (d *dyingStopper) StopProjectWorkloads(ctx context.Context, projectID string) error {
	if _ = d.recordingStopper.StopProjectWorkloads(ctx, projectID); len(d.stops) == 1 {
		runtime.Goexit()
	}
	return d.err
}

// The server stops while the project's apps are being stopped: the deletion is on record, and another server ends it
// at its first look, also when it may no longer stop the apps because their namespace is going.
func TestDeleteNowCutInTheStopIsFinished(t *testing.T) {
	for name, second := range map[string]error{"stopped again": nil, "may not stop them": errors.New("forbidden: the namespace is being terminated")} {
		t.Run(name, func(t *testing.T) {
			l := newGoesOnLab(t)
			stopper := &dyingStopper{recordingStopper: recordingStopper{pauser: &stoppingPauser{}}, err: second}
			l.svc.SetProjectWorkloadStopper(stopper)
			dead := make(chan struct{})
			go func() {
				defer close(dead)
				_ = l.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{})
			}()
			<-dead
			if got := l.row(t).Status; got != string(domain.StatusDeleting) {
				t.Fatalf("cut off in the stop the project reads %s, want DELETING: nobody would go on with it", got)
			}

			w := NewInterruptedWork(l.store, l.pauses, l.pauses, l.svc)
			w.now = func() time.Time { return time.Now().Add(20 * time.Second) }
			w.RunOnce(context.Background())
			if inst, _ := l.store.FindByProjectID(graceProject); inst != nil {
				t.Fatalf("still there: %s at %q: %s", inst.Status, inst.DeletionStep, inst.DeletionError)
			}
			if len(stopper.stops) != 2 {
				t.Fatalf("stops %v, want one by each server", stopper.stops)
			}
		})
	}
}

// A teardown that fails is the 15-minute sweep's; one that stops every server is begun three times more.
type deletionsThatEnd struct {
	calls int
	err   error
}

func (d *deletionsThatEnd) FinishInterruptedDeletion(context.Context, *domain.DatabaseInstance) error {
	d.calls++
	return d.err
}

func TestADeletionIsNotBegunAgainForEver(t *testing.T) {
	l := newGoesOnLab(t)
	for want := 0; want < 5; want++ {
		if _, err := l.svc.beginDeletionOf(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := l.row(t).PauseAttempts; got != want {
			t.Fatalf("%d begun again, want %d", got, want)
		}
		d := &deletionsThatEnd{err: errors.New("no")}
		w := NewInterruptedWork(l.store, l.pauses, l.pauses, d)
		w.now = func() time.Time { return time.Now().Add(20 * time.Second) }
		w.RunOnce(context.Background())
		w.RunOnce(context.Background())
		if got := d.calls; got != map[bool]int{true: 1, false: 0}[want < interruptedTries] {
			t.Fatalf("after %d deaths tried %d times", want, got)
		}
	}
	if err := l.store.RecordDeletionFailure(graceProject, domain.StatusDeleting, "x", "no"); err != nil {
		t.Fatal(err)
	}
	if isInterruptedDeletion(l.row(t)) {
		t.Fatal("a failed teardown is taken for an interrupted one")
	}
	if _, err := l.svc.beginDeletionOf(context.Background(), graceProject, DeprovisionOptions{}); err != nil || l.row(t).PauseAttempts != 0 {
		t.Fatal("a failure does not start the count again")
	}
}

// The database that is away must not leave the work to the slow sweep.
type awayOnce struct {
	storage.InstanceStore
	away *bool
}

func (s awayOnce) FindAll() ([]*domain.DatabaseInstance, error) {
	if *s.away {
		return nil, errors.New("connection refused")
	}
	return s.InstanceStore.FindAll()
}

func TestAnOutageOfOurDatabaseOnlyDelaysTheLook(t *testing.T) {
	l, away := newCutLab(t, domain.StatusResuming), true
	w := l.pass(&dyingServer{})
	w.instances = awayOnce{l.files, &away}
	w.RunOnce(context.Background())
	away = false
	w.RunOnce(context.Background())
	if got := l.row(t).Status; got != "ACTIVE" {
		t.Fatal(got)
	}
}

// losingClaimer hands out leases that are lost, though the run goes on: our database ended the session.
type losingClaimer struct{ lost *bool }

func (c losingClaimer) Claim(ctx context.Context, _ string, _ ProjectOperation) (func(), bool, error) {
	noteLease(ctx, func(context.Context) bool { return !*c.lost })
	return func() {}, true, nil
}

// A living server whose lease is gone stops before its next step and writes nothing: another one is at it.
func TestARunWithoutItsLeaseDoesNothingMore(t *testing.T) {
	for name, kind := range map[string]struct {
		from, row domain.ProvisioningStage
		lostAt    string
		run       func(*PauseService) error
	}{
		"pause, while the backup runs":   {"ACTIVE", domain.StatusPausing, "backup asked", func(s *PauseService) error { return s.Pause(context.Background(), observedPauseProject, "manual") }},
		"pause, while the database ends": {"ACTIVE", domain.StatusPausing, "database off", func(s *PauseService) error { return s.Pause(context.Background(), observedPauseProject, "manual") }},
		"resume":                         {domain.StatusPaused, domain.StatusResuming, "database on", func(s *PauseService) error { return s.Resume(context.Background(), observedPauseProject) }},
	} {
		t.Run(name, func(t *testing.T) {
			l, d, lost := newCutLab(t, kind.from), &dyingServer{}, false
			d.onDo = func(what string) { lost = lost || what == kind.lostAt }
			s := l.server(d)
			s.claimer = losingClaimer{&lost}
			err := kind.run(s)
			if got := l.row(t); !errors.Is(err, errLeaseLost) || got.Status != string(kind.row) || got.FailureReason != "" {
				t.Fatalf("err %v, row %s %q, did %v", err, got.Status, got.FailureReason, d.did)
			}
			if last := d.did[len(d.did)-1]; last != kind.lostAt && last != "backup looked at" {
				t.Fatalf("went on to %q", last)
			}
			l.pass(&dyingServer{}).RunOnce(context.Background())
			if got := l.row(t).Status; got == string(kind.row) {
				t.Fatalf("nobody finished it: %s", got)
			}
		})
	}
}

// losesWhenBegun loses the lease once the row says DELETING.
type losesWhenBegun struct{ lost *bool }

func (l losesWhenBegun) ProjectDeleting(string) { *l.lost = true }

// The same for the teardown after the 7 days, whether the lease goes before it is begun or after.
func TestATeardownWithoutItsLeaseDoesNothingMore(t *testing.T) {
	for _, begun := range []bool{false, true} {
		l, lost := newGoesOnLab(t), !begun
		l.svc.SetOperationClaimer(losingClaimer{&lost})
		l.svc.AddDeletionObserver(losesWhenBegun{&lost})
		if err := l.svc.DeprovisionWithOptions(context.Background(), graceProject, DeprovisionOptions{}); !errors.Is(err, errLeaseLost) {
			t.Fatal(err)
		}
		if row := l.row(t); isInterruptedDeletion(row) != begun || row.DeletionError != "" {
			t.Fatalf("begun %t: %s %q", begun, row.Status, row.DeletionError)
		}
	}
}

// A suspended account's resume is not finished for it, however it was cut off.
func TestASuspendedAccountsResumeStaysCut(t *testing.T) {
	svc, pauser := pausedProjectInOrg(t, "o")
	inst, _ := svc.instances.FindByProjectID("p1")
	inst.Status = string(domain.StatusResuming)
	if err := svc.instances.Update(inst); err != nil {
		t.Fatal(err)
	}
	w := NewInterruptedWork(svc.instances, svc, svc, nil)
	w.now = func() time.Time { return time.Now().Add(20 * time.Second) }
	w.RunOnce(context.Background())
	if pauser.resumeCalls != 0 {
		t.Fatal("the database of a suspended account was started")
	}
}

// hangingPauses is a pause on a machine that does not answer.
type hangingPauses struct {
	*PauseService
	began, end chan struct{}
}

func (h hangingPauses) PauseStuck(context.Context, string, string, func() error) error {
	close(h.began)
	<-h.end
	return errClusterCut
}

// A pause that hangs holds no deletion up: each has a turn of its own.
func TestAHangingPauseHoldsNoDeletionUp(t *testing.T) {
	l := newGoesOnLab(t)
	if _, err := l.svc.beginDeletionOf(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := l.store.Create(&domain.DatabaseInstance{ProjectID: "hangs", OrgID: "o", Status: string(domain.StatusPausing), DeploymentMode: domain.ModeK8s, Tier: domain.Free}); err != nil {
		t.Fatal(err)
	}
	h := hangingPauses{l.pauses, make(chan struct{}), make(chan struct{})}
	defer close(h.end)
	w := NewInterruptedWork(l.store, h, h, l.svc)
	w.now = func() time.Time { return time.Now().Add(20 * time.Second) }
	go w.look(context.Background(), false)
	<-h.began
	w.look(context.Background(), true)
	if inst, _ := l.store.FindByProjectID(graceProject); inst != nil {
		t.Fatalf("the deletion waits: %s", inst.Status)
	}
}
