package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1395: the platform dies around the opening of a restored database. A database customers may write to is
// never reported as a restore to start again.

// noNewTarget is the settler of restores into a new project, which these are not.
type noNewTarget struct{}

func (noNewTarget) SettleAbandonedRestore(context.Context, domain.RestoreJob) (bool, error) {
	return false, errInjectedStop
}

// deadRun is a job whose server died, and the platform that settles it.
type deadRun struct {
	jobs  *fakeRestoreJobStore
	orch  *RestoreOrchestrator
	clock *movableClock
	rows  storage.InstanceStore
}

func newDeadRun(t *testing.T, rows storage.InstanceStore, id string) deadRun {
	t.Helper()
	clock := &movableClock{t: time.Unix(3_000_000, 0)}
	jobs := newOwnedJobs(clock.now)
	err := jobs.UpsertRestoreJob(context.Background(), &domain.RestoreJob{ID: id, SourceProjectID: "proj-a", NewProjectID: "proj-a",
		Mode: domain.RestoreModeInPlace, Status: domain.RestoreStatusRunning, CurrentStep: domain.RestoreStepChecking, Owner: "dead"})
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Hour)
	return deadRun{jobs: jobs, clock: clock, rows: rows, orch: restartedPlatform(jobs, rows, "live", clock)}
}

func restartedPlatform(jobs *fakeRestoreJobStore, rows storage.InstanceStore, name string, clock *movableClock) *RestoreOrchestrator {
	orch := ownedOrchestrator(jobs, name, clock)
	orch.instances = rows
	orch.SetTargetSettler(noNewTarget{})
	return orch
}

// sweep is two looks, far enough apart for the silence to be confirmed.
func (d deadRun) sweep(t *testing.T) {
	t.Helper()
	for range 2 {
		if err := d.orch.SweepAbandoned(context.Background()); err != nil {
			t.Fatal(err)
		}
		d.clock.advance(restoreSilenceMargin(d.orch.heartbeat))
	}
}

// stored is the job as written; read is the job as a caller of the API is answered.
func (d deadRun) stored(t *testing.T, id string) domain.RestoreJob {
	t.Helper()
	job, err := d.jobs.FindRestoreJob(context.Background(), "proj-a", id)
	if err != nil || job == nil {
		t.Fatalf("job %v %v", job, err)
	}
	return *job
}

func (d deadRun) read(t *testing.T, id string) domain.RestoreJob {
	t.Helper()
	job, err := d.orch.Get(context.Background(), "proj-a", id)
	if err != nil || job == nil {
		t.Fatalf("job %v %v", job, err)
	}
	return *job
}

func wantJob(t *testing.T, job domain.RestoreJob, status, reason string) {
	t.Helper()
	if job.Status != status || job.FailureReason != reason {
		t.Fatalf("job %s %q, want %s %q", job.Status, job.FailureReason, status, reason)
	}
}

// requireNoNewRestoreAdvised refuses every sentence that sends a customer to restore again.
func requireNoNewRestoreAdvised(t *testing.T, sentences ...string) {
	t.Helper()
	for _, said := range sentences {
		for _, advice := range []string{"restore again from", "Restore again from", "start it again", "start the restore again"} {
			if strings.Contains(said, advice) {
				t.Fatalf("tells a customer to restore again: %q", said)
			}
		}
	}
}

// pgDiedAt is the row a Postgres restore job leaves where its server stops at the given opening write: 1 is the
// restore's, 2 the one of the copy put back.
func pgDiedAt(t *testing.T, documentDB bool, id string, opening int, arrange func(pgOpened)) *domain.DatabaseInstance {
	t.Helper()
	o := newPgOpened(t, documentDB)
	if arrange != nil {
		arrange(o)
	}
	var left *domain.DatabaseInstance
	seen := 0
	o.kube.onOpening = func() {
		if seen++; seen == opening {
			left = stopRowOf(t, o.inPlaceWorld).Clone()
		}
	}
	ctx, _ := asJob(id)
	_ = o.restore(ctx)
	if left == nil {
		t.Fatalf("the database was opened %d times, not %d", seen, opening)
	}
	return left
}

// afterRestart is a platform that finds that row and the job still RUNNING.
func afterRestart(t *testing.T, documentDB bool, left *domain.DatabaseInstance, landed bool) (pgOpened, deadRun) {
	t.Helper()
	o := newPgOpened(t, documentDB)
	if err := o.instances.Update(left.Clone()); err != nil {
		t.Fatal(err)
	}
	if !landed {
		o.mock.CRDs[srcCluster] = k8s.WithUnmatchedHold(o.mock.CRDs[srcCluster])
	}
	return o, newDeadRun(t, o.instances, "job-1")
}

func TestAPostgresDatabaseOpenedBeforeOurServerDiedIsNotAFailedRestore(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		left := pgDiedAt(t, documentDB, "job-1", 1, nil)
		t.Run("the pass starts the project first", func(t *testing.T) {
			o, d := afterRestart(t, documentDB, left, true)
			o.pass(context.Background())
			requirePgRunning(t, o)
			d.sweep(t)
			wantJob(t, d.stored(t, "job-1"), domain.RestoreStatusCompleted, "")
		})
		t.Run("the job is settled first", func(t *testing.T) {
			o, d := afterRestart(t, documentDB, left, true)
			d.sweep(t)
			wantJob(t, d.stored(t, "job-1"), domain.RestoreStatusFailed, RestoreOpeningUnknownReason)
			row := stopRowOf(t, o.inPlaceWorld)
			if row.FailureReason != interruptedOpeningReason(row) {
				t.Fatalf("project says %q", row.FailureReason)
			}
			requireNoNewRestoreAdvised(t, row.FailureReason, d.read(t, "job-1").FailureReason)
			o.pass(context.Background())
			requirePgRunning(t, o)
			wantJob(t, d.read(t, "job-1"), domain.RestoreStatusCompleted, "")
		})
		t.Run("the pass marks it stopped and cannot check it yet", func(t *testing.T) {
			o, d := afterRestart(t, documentDB, left, true)
			o.kube.unreadable = func() bool { return true }
			o.pass(context.Background())
			d.sweep(t)
			row := requireKept0(t, o)
			requireNoNewRestoreAdvised(t, row.FailureReason, d.read(t, "job-1").FailureReason)
			if !strings.Contains(row.FailureReason, "in backup safety-1") {
				t.Errorf("the copy is no longer named: %q", row.FailureReason)
			}
		})
	})
}

// requireKept0 is a project left stopped by a platform that replaced nothing itself.
func requireKept0(t *testing.T, o pgOpened) *domain.DatabaseInstance {
	t.Helper()
	row := stopRowOf(t, o.inPlaceWorld)
	if row.Status != string(domain.StatusRestoring) || row.CurrentStep != domain.RestoreStepRestoreStopped {
		t.Fatalf("project %s %s", row.Status, row.CurrentStep)
	}
	return row
}

func TestADatabaseThatStayedShutCanBeRestoredAgain(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		left := pgDiedAt(t, documentDB, "job-1", 1, nil)
		for name, arrange := range map[string]func(pgOpened){
			"the cluster is shut": func(pgOpened) {},
			"the cluster is gone": func(o pgOpened) { delete(o.mock.CRDs, srcCluster) },
		} {
			t.Run(name, func(t *testing.T) {
				o, d := afterRestart(t, documentDB, left, false)
				arrange(o)
				d.sweep(t)
				o.pass(context.Background())
				row := requireKept0(t, o)
				if !strings.HasPrefix(row.FailureReason, RestoreNotOpenedReason) || !strings.Contains(row.FailureReason, "safety-1") {
					t.Fatalf("project says %q", row.FailureReason)
				}
				wantJob(t, d.read(t, "job-1"), domain.RestoreStatusFailed, row.FailureReason)
			})
		}
	})
}

func TestACopyPutBackAndOpenedIsNotSaidToBeTheRestore(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		left := pgDiedAt(t, documentDB, "job-1", 1, nil)
		putBack := pgDiedAt(t, documentDB, "job-1", 1, func(o pgOpened) { o.replaceErrs = []error{errInjectedStop} })
		if openedByPutBack(left) || !openedByPutBack(putBack) {
			t.Fatalf("records %s and %s", left.RollbackLog, putBack.RollbackLog)
		}
		o, d := afterRestart(t, documentDB, putBack, true)
		d.sweep(t)
		requireNoNewRestoreAdvised(t, stopRowOf(t, o.inPlaceWorld).FailureReason, d.stored(t, "job-1").FailureReason)
		o.pass(context.Background())
		requirePgRunning(t, o)
		wantJob(t, d.read(t, "job-1"), domain.RestoreStatusFailed, restorePutBackRunningReason)
	})
}

func TestADeathAfterTheProjectWasStartedCompletesTheJob(t *testing.T) {
	restored := map[string]func(*testing.T) storage.InstanceStore{
		"mysql": func(t *testing.T) storage.InstanceStore {
			o := newOpenedLab(t)
			ctx, _ := asJob("job-1")
			if err := o.restore(ctx); err != nil {
				t.Fatal(err)
			}
			return o.instances
		},
		"single host": func(t *testing.T) storage.InstanceStore {
			w, restorer := newInPlaceWorld(t, inPlaceProject())
			ctx, _ := asJob("job-1")
			if err := restorer.Restore(ctx, w, "proj-a", restoreAt()); err != nil {
				t.Fatal(err)
			}
			return w.instances
		},
	}
	for name, documentDB := range pgTypes {
		restored[name] = func(t *testing.T) storage.InstanceStore {
			o := newPgOpened(t, documentDB)
			ctx, _ := asJob("job-1")
			if err := o.restore(ctx); err != nil {
				t.Fatal(err)
			}
			return o.instances
		}
	}
	for name, restore := range restored {
		t.Run(name, func(t *testing.T) {
			d := newDeadRun(t, restore(t), "job-1")
			d.sweep(t)
			wantJob(t, d.stored(t, "job-1"), domain.RestoreStatusCompleted, "")
		})
	}
}

// MySQL and a single host: the row at the replacing step, after the write that records the opening.
func TestAMySQLOrSingleHostDatabaseBeingOpenedIsNotAFailedRestore(t *testing.T) {
	t.Run("mysql", func(t *testing.T) {
		first := newOpenedLab(t)
		var left *domain.DatabaseInstance
		first.kube.onOpening = func() { left = stopRowOf(t, first.inPlaceWorld).Clone() }
		ctx, _ := asJob("job-1")
		if err := first.restore(ctx); err != nil || left == nil {
			t.Fatal(err)
		}
		o := newOpenedLab(t)
		o.lab.mock.CRDs[sourceClusterKey] = first.lab.mock.CRDs[sourceClusterKey]
		if err := o.instances.Update(left); err != nil {
			t.Fatal(err)
		}
		d := newDeadRun(t, o.instances, "job-1")
		d.sweep(t)
		requireNoNewRestoreAdvised(t, stopRowOf(t, o.inPlaceWorld).FailureReason, d.stored(t, "job-1").FailureReason)
		o.recovery().RecoverInterruptedInPlaceRestores(context.Background())
		requireRunning(t, o)
		wantJob(t, d.read(t, "job-1"), domain.RestoreStatusCompleted, "")
	})
	t.Run("single host", func(t *testing.T) {
		w, restorer := newInPlaceWorld(t, inPlaceProject())
		var left *domain.DatabaseInstance
		w.probeErrs = nil
		admitted := &admitHook{inPlaceWorld: w, before: func() { left = stopRowOf(t, w).Clone() }}
		ctx, _ := asJob("job-1")
		if err := restorer.Restore(ctx, admitted, "proj-a", restoreAt()); err != nil || left == nil {
			t.Fatal(err)
		}
		if err := w.instances.Update(left); err != nil {
			t.Fatal(err)
		}
		recoveryOf(w, w).RecoverInterruptedInPlaceRestores(context.Background())
		d := newDeadRun(t, w.instances, "job-1")
		d.sweep(t)
		row := stopRowOf(t, w)
		requireNoNewRestoreAdvised(t, row.FailureReason, d.stored(t, "job-1").FailureReason)
		wantJob(t, d.stored(t, "job-1"), domain.RestoreStatusFailed, RestoreOpeningUnknownReason)
	})
}

type admitHook struct {
	*inPlaceWorld
	before func()
}

func (a *admitHook) AdmitCustomers(context.Context, *domain.DatabaseInstance) error {
	a.before()
	return nil
}

// Before the opening nothing changes: after the remove and during the replay the database is gone or shut.
func TestARestoreThatDiedBeforeOpeningStillSaysToStartAgain(t *testing.T) {
	for name, earlier := range map[string]bool{"first restore": false, "second restore": true} {
		t.Run(name, func(t *testing.T) { requireStartAgainAfterADeathInTheReplay(t, earlier) })
	}
}

func requireStartAgainAfterADeathInTheReplay(t *testing.T, earlier bool) {
	t.Helper()
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	if earlier {
		ctx, _ := asJob("job-0")
		if err := restorer.Restore(ctx, w, "proj-a", restoreAt()); err != nil {
			t.Fatal(err)
		}
	}
	var left *domain.DatabaseInstance
	replacing := &replaceHook{inPlaceWorld: w, during: func() { left = stopRowOf(t, w).Clone() }}
	ctx, _ := asJob("job-1")
	if err := restorer.Restore(ctx, replacing, "proj-a", restoreAt()); err != nil || left == nil {
		t.Fatal(err)
	}
	if err := w.instances.Update(left); err != nil {
		t.Fatal(err)
	}
	d := newDeadRun(t, w.instances, "job-1")
	d.sweep(t)
	wantJob(t, d.read(t, "job-1"), domain.RestoreStatusFailed, abandonedRestoreReason)
	if got := stopRowOf(t, w).FailureReason; !strings.HasPrefix(got, InPlaceInterruptedReason) &&
		!strings.Contains(got, "in backup safety-1") {
		t.Fatalf("project says %q", got)
	}
}

type replaceHook struct {
	*inPlaceWorld
	during func()
}

func (r *replaceHook) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	r.during()
	return r.inPlaceWorld.ReplaceDatabase(ctx, inst, target)
}

// The run stopped the project with its own sentence and died before it wrote the job.
func TestAJobWhoseRunStoppedTheProjectSaysWhatTheProjectSays(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		o := newPgOpened(t, documentDB)
		o.probeErrs = []error{errInjectedStop}
		ctx, _ := asJob("job-1")
		_ = o.restore(ctx)
		said := requireKept(t, o).FailureReason
		d := newDeadRun(t, o.instances, "job-1")
		d.sweep(t)
		wantJob(t, d.stored(t, "job-1"), domain.RestoreStatusFailed, said)
		requireNoNewRestoreAdvised(t, said, stopRowOf(t, o.inPlaceWorld).FailureReason)
	})
}

// unreadableRows is the platform database failing to answer for the project.
type unreadableRows struct {
	storage.InstanceStore
	down bool
}

func (u *unreadableRows) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	if u.down {
		return nil, errInjectedStop
	}
	return u.InstanceStore.FindByProjectID(id)
}

func TestAJobIsNotSettledWhileItsProjectCannotBeRead(t *testing.T) {
	o := newPgOpened(t, false)
	ctx, _ := asJob("job-1")
	if err := o.restore(ctx); err != nil {
		t.Fatal(err)
	}
	rows := &unreadableRows{InstanceStore: o.instances, down: true}
	d := newDeadRun(t, rows, "job-1")
	d.sweep(t)
	if got := d.stored(t, "job-1"); got.Status != domain.RestoreStatusRunning {
		t.Fatalf("decided without the project: %s %q", got.Status, got.FailureReason)
	}
	rows.down = false
	// The job is held by the settling that failed; it takes new looks.
	d.sweep(t)
	d.sweep(t)
	wantJob(t, d.stored(t, "job-1"), domain.RestoreStatusCompleted, "")
}

func TestTwoCopiesSettleTheSameOpenedRestoreOnce(t *testing.T) {
	o := newPgOpened(t, false)
	ctx, _ := asJob("job-1")
	if err := o.restore(ctx); err != nil {
		t.Fatal(err)
	}
	d := newDeadRun(t, o.instances, "job-1")
	other := d
	other.orch = restartedPlatform(d.jobs, o.instances, "other", d.clock)
	done := make(chan struct{})
	for _, copy := range []deadRun{d, other} {
		go func() {
			defer func() { done <- struct{}{} }()
			for range 4 {
				_ = copy.orch.SweepAbandoned(context.Background())
				copy.clock.advance(restoreSilenceMargin(copy.orch.heartbeat))
			}
		}()
	}
	<-done
	<-done
	d.sweep(t)
	wantJob(t, d.stored(t, "job-1"), domain.RestoreStatusCompleted, "")
}

// Jobs written with the old words, and a project that is gone.
func TestAJobStoredWithTheOldWordsIsReadByItsProject(t *testing.T) {
	ran := func(rows *domain.DatabaseInstance) {
		rows.RollbackLog, _ = withOpeningBy("", "job-1")
		rows.RollbackLog, _ = withRunning(rows.RollbackLog, time.Now())
	}
	opening := func(rows *domain.DatabaseInstance) {
		rows.RollbackLog, _ = withOpeningBy("", "job-1")
		rows.Status, rows.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	}
	for name, tc := range map[string]struct {
		row    func(*domain.DatabaseInstance)
		job    string
		reason string
	}{
		"the project has run on it": {ran, "job-1", restoreRanReason},
		"it may be open":            {opening, "job-1", RestoreOpeningUnknownReason},
		"no record of the job":      {func(*domain.DatabaseInstance) {}, "job-1", abandonedRestoreReason},
		"another job's record":      {ran, "job-2", abandonedRestoreReason},
	} {
		t.Run(name, func(t *testing.T) {
			project := inPlaceProject()
			tc.row(project)
			w, _ := newInPlaceWorld(t, project)
			d := newDeadRun(t, w.instances, tc.job)
			job := d.stored(t, tc.job)
			job.Status, job.FailureReason = domain.RestoreStatusFailed, abandonedRestoreReason
			if err := d.jobs.UpsertRestoreJob(context.Background(), &job); err != nil {
				t.Fatal(err)
			}
			wantJob(t, d.read(t, tc.job), domain.RestoreStatusFailed, tc.reason)
		})
	}
	t.Run("the project is gone", func(t *testing.T) {
		w, _ := newInPlaceWorld(t, &domain.DatabaseInstance{ProjectID: "another"})
		d := newDeadRun(t, w.instances, "job-1")
		d.sweep(t)
		wantJob(t, d.read(t, "job-1"), domain.RestoreStatusFailed, abandonedRestoreReason)
	})
}

// A run that only lost its lease still closes a project the pass marked with the new words.
func TestARunThatOutlivedThePassStillStartsItsOpenedProject(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	lost := &admitHook{inPlaceWorld: w, before: func() {
		w.loseLease()
		recoveryOf(w, w).RecoverInterruptedInPlaceRestores(context.Background())
		if row := stopRowOf(t, w); row.CurrentStep != domain.RestoreStepRestoreStopped {
			t.Fatalf("the pass left it at %s", row.CurrentStep)
		}
	}}
	ctx, _ := asJob("job-1")
	if err := restorer.Restore(ctx, lost, "proj-a", restoreAt()); err != nil {
		t.Fatalf("Restore = %v", err)
	}
	if row := stopRowOf(t, w); row.Status != string(domain.StatusActive) || row.FailureReason != "" {
		t.Fatalf("project %s %q", row.Status, row.FailureReason)
	}
}

func TestAJobWhoseEndCannotBeWrittenIsSettledByALaterLook(t *testing.T) {
	o := newPgOpened(t, false)
	ctx, _ := asJob("job-1")
	if err := o.restore(ctx); err != nil {
		t.Fatal(err)
	}
	d := newDeadRun(t, o.instances, "job-1")
	d.jobs.settleErr = errInjectedStop
	d.sweep(t)
	if got := d.stored(t, "job-1"); got.Status != domain.RestoreStatusRunning {
		t.Fatalf("job %s", got.Status)
	}
	d.jobs.settleErr = nil
	d.sweep(t)
	d.sweep(t)
	wantJob(t, d.stored(t, "job-1"), domain.RestoreStatusCompleted, "")
}

// An earlier restore left its database opened and unproved; the next one's server dies during its replay.
func TestAnEarlierOpeningSaysNothingOfTheDatabaseBeingReplayed(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	earlier := inPlaceProject()
	earlier.Status, earlier.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	earlier.RollbackLog, _ = withOpeningBy("", "job-0")
	earlier.RollbackLog, _ = withOpenedRecord(earlier.RollbackLog, "job-0")
	if err := w.instances.Update(earlier); err != nil {
		t.Fatal(err)
	}
	var left *domain.DatabaseInstance
	replacing := &replaceHook{inPlaceWorld: w, during: func() { left = stopRowOf(t, w).Clone() }}
	ctx, _ := asJob("job-1")
	if err := restorer.Restore(ctx, replacing, "proj-a", restoreAt()); err != nil || left == nil {
		t.Fatal(err)
	}
	if openingMayHaveHappened(left) {
		t.Fatalf("records %s", left.RollbackLog)
	}
	if err := w.instances.Update(left); err != nil {
		t.Fatal(err)
	}
	d := newDeadRun(t, w.instances, "job-1")
	d.sweep(t)
	wantJob(t, d.stored(t, "job-1"), domain.RestoreStatusFailed, abandonedRestoreReason)
	if got := stopRowOf(t, w).FailureReason; strings.HasPrefix(got, RestoreOpeningUnknownReason) {
		t.Fatalf("project says %q", got)
	}
}

func TestACopyPutBackThatStayedShutSaysSo(t *testing.T) {
	left := pgDiedAt(t, false, "job-1", 1, func(o pgOpened) { o.replaceErrs = []error{errInjectedStop} })
	o, d := afterRestart(t, false, left, false)
	d.sweep(t)
	o.pass(context.Background())
	row := requireKept0(t, o)
	if !strings.HasPrefix(row.FailureReason, "the restore did not complete. We put your data from before it back, but we could not open") {
		t.Fatalf("project says %q", row.FailureReason)
	}
	wantJob(t, d.read(t, "job-1"), domain.RestoreStatusFailed, row.FailureReason)
}

// refusingRows refuses the writes a test names.
type refusingRows struct {
	storage.InstanceStore
	refuse func(*domain.DatabaseInstance) bool
}

func (r *refusingRows) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if r.refuse(inst) {
		return errInjectedStop
	}
	return r.InstanceStore.UpdateIfStatus(inst, expected)
}

func (r *refusingRows) UpdateRestoreRun(inst *domain.DatabaseInstance, step, rollbackLog string) error {
	if r.refuse(inst) {
		return errInjectedStop
	}
	return r.InstanceStore.UpdateRestoreRun(inst, step, rollbackLog)
}

// A single host opens its database whether or not that could be written: nothing there checks it later.
func TestAnOpeningThatCannotBeRecordedOnASingleHostStillOpens(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	restorer.after = immediately
	restorer.instances = &refusingRows{InstanceStore: w.instances, refuse: func(inst *domain.DatabaseInstance) bool {
		_, recorded := openedByRecord(inst.RollbackLog)
		return recorded && inst.Status == string(domain.StatusRestoring)
	}}
	ctx, _ := asJob("job-1")
	if err := restorer.Restore(ctx, w, "proj-a", restoreAt()); err != nil {
		t.Fatalf("Restore = %v", err)
	}
	if row := stopRowOf(t, w); row.Status != string(domain.StatusActive) {
		t.Fatalf("project %s", row.Status)
	}
}

// What cannot be written is logged and changes nothing: the old record only makes a later death say less.
func TestRecordsThatCannotBeWrittenAreLeft(t *testing.T) {
	project := inPlaceProject()
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	project.RollbackLog, _ = withOpenedRecord("", "job-0")
	project.FailureReason = RestoreOpeningUnknownReason
	w, restorer := newInPlaceWorld(t, project)
	rows := &refusingRows{InstanceStore: w.instances, refuse: func(*domain.DatabaseInstance) bool { return true }}
	restorer.instances = rows
	restorer.after = immediately
	restorer.forgetOpened(stopRowOf(t, w))
	s := recoveryOf(w, w)
	s.store = rows
	s.sayShutAfterAll(stopRowOf(t, w))
	if row := stopRowOf(t, w); row.RollbackLog != project.RollbackLog || row.FailureReason != RestoreOpeningUnknownReason {
		t.Fatalf("project %q, records %s", row.FailureReason, row.RollbackLog)
	}
}
