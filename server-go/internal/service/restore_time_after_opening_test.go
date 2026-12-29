package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// finishedLog is a rollback log saying the project ran on the database of each job at the time given.
func finishedLog(t *testing.T, finished map[string]time.Time) string {
	t.Helper()
	log := ""
	for _, job := range slices.Sorted(maps.Keys(finished)) {
		opened, err := withOpeningBy(log, job)
		if err == nil {
			log, err = withRunning(opened, finished[job])
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return log
}

// askTime is a restore to at of a project whose row and earlier jobs are given.
func askTime(t *testing.T, status domain.ProvisioningStage, log string, jobs []domain.RestoreJob, at time.Time, born ...time.Time) error {
	t.Helper()
	adapter, _ := inPlaceAdapter(t, "completed")
	adapter.SetRestoreTargetGuard(refusingGuard{})
	adapter.SetArchiveReader(reading(forkedAt(born...)))
	adapter.SetRestoreHistory(restoreHistory{jobs: jobs})
	inst := backedUpSource()
	inst.Status, inst.RollbackLog = string(status), log
	_, err := adapter.InPlaceRecoveryTarget(context.Background(), inst, domain.RestoreRequest{TargetTime: zonedAt(at)})
	return err
}

// endedJob is a job that got to the check; an empty reason is one that completed.
func endedJob(id, reason string, from, to time.Time) domain.RestoreJob {
	status := domain.RestoreStatusFailed
	if reason == "" {
		status = domain.RestoreStatusCompleted
	}
	job := reached(domain.RestoreStepChecking, inPlaceJob(status, reason, from, to))
	job.ID = id
	return job
}

var (
	openedUnchecked  = fmt.Sprintf(RestoreOpenedUncheckedFormat, "b-1")
	putBackUnchecked = fmt.Sprintf(RestorePutBackUncheckedFormat, "b-1")
)

// requireTimes checks that each of accepted can be restored and each of refused cannot.
func requireTimes(t *testing.T, ask func(time.Time) error, accepted, refused []time.Time) {
	t.Helper()
	for _, at := range accepted {
		if err := ask(at); err != nil {
			t.Errorf("%s refused: %v", at.Format("15:04:05"), err)
		}
	}
	for _, at := range refused {
		if err := ask(at); !errors.Is(err, ErrRestoreTimeInFailedRestore) {
			t.Errorf("%s not refused: %v", at.Format("15:04:05"), err)
		}
	}
}

// EXC-1388: the pass finishes a first restore, the project runs, a second restore follows. The times between
// the two stay the project's own however the second ends.
func TestATimeBetweenAFinishedRestoreAndTheNext(t *testing.T) {
	firsts := map[string]struct {
		reason string
		born   []time.Time
	}{
		"opened":             {openedUnchecked, []time.Time{decDay(12, 2)}},
		"put back unchecked": {putBackUnchecked, []time.Time{decDay(12, 2), decDay(12, 10)}},
		"our server died":    {abandonedRestoreReason, []time.Time{decDay(12, 2)}},
		"died while opening": {RestoreOpeningUnknownReason, []time.Time{decDay(12, 2)}},
	}
	seconds := map[string]struct {
		status   domain.ProvisioningStage
		reason   string
		born     []time.Time
		finished bool
	}{
		"no second":                 {status: domain.StatusActive, reason: "none"},
		"second completed":          {status: domain.StatusActive, born: []time.Time{decDay(18, 3)}},
		"second put back":           {status: domain.StatusActive, reason: putBackReason, born: []time.Time{decDay(18, 3), decDay(18, 10)}},
		"second opened, pass":       {status: domain.StatusActive, reason: openedUnchecked, born: []time.Time{decDay(18, 3)}, finished: true},
		"second failed and stopped": {status: domain.StatusRestoring, reason: notPutBackReason, born: []time.Time{decDay(18, 3)}},
	}
	for first, f := range firsts {
		for second, s := range seconds {
			t.Run(first+"/"+second, func(t *testing.T) {
				jobs := []domain.RestoreJob{endedJob("job-1", f.reason, decDay(12, 0), decDay(12, 12))}
				finished := map[string]time.Time{"job-1": decDay(12, 13)}
				if s.reason != "none" {
					jobs = append(jobs, endedJob("job-2", s.reason, decDay(18, 0), decDay(18, 12)))
				}
				if s.finished {
					finished["job-2"] = decDay(18, 13)
				}
				born := slices.Concat(f.born, s.born)
				log := finishedLog(t, finished)
				requireTimes(t, func(at time.Time) error { return askTime(t, s.status, log, jobs, at, born...) },
					[]time.Time{decDay(12, 30), decDay(17, 0)}, nil)
				// The attempt of a put back stays refused.
				if len(f.born) == 2 {
					requireTimes(t, func(at time.Time) error { return askTime(t, s.status, log, jobs, at, born...) },
						nil, []time.Time{decDay(12, 2), decDay(12, 9)})
				}
			})
		}
	}
}

// A first restore nobody finished: what a later one put back, and proved, is the project's own from there on.
func TestATimeAfterALaterPutBackCanBeRestored(t *testing.T) {
	jobs := []domain.RestoreJob{
		endedJob("job-1", openedUnchecked, decDay(12, 0), decDay(12, 12)),
		endedJob("job-2", putBackReason, decDay(18, 0), decDay(18, 12)),
	}
	born := []time.Time{decDay(12, 2), decDay(18, 3), decDay(18, 10)}
	requireTimes(t, func(at time.Time) error { return askTime(t, domain.StatusActive, "", jobs, at, born...) },
		[]time.Time{decDay(11, 0), decDay(20, 0)}, []time.Time{decDay(12, 30), decDay(18, 5)})
}

// A failover after the restore makes a branch too; it takes no time back.
func TestAFailoverAfterAFinishedRestoreTakesNoTimeBack(t *testing.T) {
	for _, reason := range []string{openedUnchecked, putBackUnchecked, abandonedRestoreReason, RestoreOpeningUnknownReason, restoreRanReason} {
		jobs := []domain.RestoreJob{endedJob("job-1", reason, decDay(12, 0), decDay(12, 12))}
		log := finishedLog(t, map[string]time.Time{"job-1": decDay(12, 13)})
		requireTimes(t, func(at time.Time) error {
			return askTime(t, domain.StatusActive, log, jobs, at, decDay(12, 2), decDay(14, 0))
		}, []time.Time{decDay(12, 30), decDay(13, 59), decDay(15, 0)}, nil)
	}
}

// Our clock 2 minutes behind the store's. The put back's attempt stays refused, later times are accepted.
func TestOurClockBehindChangesNoTime(t *testing.T) {
	const behind = 2 * time.Minute
	for _, reason := range []string{putBackUnchecked, abandonedRestoreReason, restorePutBackRunningReason} {
		jobs := []domain.RestoreJob{endedJob("job-1", reason, decDay(12, 0), decDay(12, 12))}
		log := finishedLog(t, map[string]time.Time{"job-1": decDay(12, 10).Add(30*time.Second - behind)})
		requireTimes(t, func(at time.Time) error {
			return askTime(t, domain.StatusActive, log, jobs, at, decDay(12, 2), decDay(12, 10))
		}, []time.Time{decDay(12, 10), decDay(20, 0)}, []time.Time{decDay(12, 2), decDay(12, 9)})
	}
}

// Our server died, its job was failed, and the replacement promoted only then: the finish is later than the job.
func TestABranchMadeAfterTheJobWasFailedCountsUpToTheFinish(t *testing.T) {
	for _, reason := range []string{abandonedRestoreReason, RestoreOpeningUnknownReason, restoreRanReason} {
		jobs := []domain.RestoreJob{endedJob("job-1", reason, decDay(12, 0), decDay(12, 3))}
		log := finishedLog(t, map[string]time.Time{"job-1": decDay(12, 30)})
		requireTimes(t, func(at time.Time) error {
			return askTime(t, domain.StatusActive, log, jobs, at, decDay(12, 2), decDay(12, 20))
		}, []time.Time{decDay(12, 20), decDay(13, 0)}, []time.Time{decDay(12, 5)})
	}
}

// A record that cannot be read is no record.
func TestABrokenRecordOfAFinishedRestoreLetsNothingThrough(t *testing.T) {
	jobs := []domain.RestoreJob{endedJob("job-1", openedUnchecked, decDay(12, 0), decDay(12, 12))}
	for name, log := range map[string]string{
		"empty": "", "not a log": "{not json",
		"no time":  `[{"name":"restore-finished","ok":true,"forFailure":"job-1"}]`,
		"bad time": `[{"name":"restore-finished","ok":true,"forFailure":"job-1 yesterday"}]`,
		"another":  `[{"name":"restore-finished","ok":true,"forFailure":"job-9 2026-12-17T12:13:00Z"}]`,
	} {
		if err := askTime(t, domain.StatusActive, log, jobs, decDay(20, 0), decDay(12, 2)); !errors.Is(err, ErrRestoreTimeInFailedRestore) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTheRecordsOfFinishedRestoresStayBounded(t *testing.T) {
	log, err := "", error(nil)
	for i := range 3 * restoreCopiesKept {
		if log, err = withOpeningBy(log, fmt.Sprintf("job-%d", i)); err == nil {
			log, err = withRunning(log, decDay(12, 0))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	kept := finishedRestores(log)
	if _, newest := kept[fmt.Sprintf("job-%d", 3*restoreCopiesKept-1)]; len(kept) != restoreCopiesKept || !newest {
		t.Errorf("%d records, newest kept %v", len(kept), newest)
	}
}

// asJob is the context a restore job gives its run.
func asJob(id string) (context.Context, *[]string) {
	return phasesOf(context.WithValue(context.Background(), restoreJobKey{}, id))
}

// restoreAsJob runs one restore on the real adapter and gives the job it leaves.
func restoreAsJob(o pgOpened, id string, from, to time.Time) domain.RestoreJob {
	ctx, phases := asJob(id)
	err := o.restore(ctx)
	reason := ""
	if err != nil {
		reason = publicRestoreFailure(err)
	}
	job := endedJob(id, reason, from, to)
	job.CurrentStep = (*phases)[len(*phases)-1]
	return job
}

// Three restores on the real run and pass: finished by the pass, then a second that completes or is put back,
// then a third that fails and leaves the project stopped.
func TestTheWholeWayThroughThreeRestores(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		for name, putBack := range map[string]bool{"second completes": false, "second is put back and finished": true} {
			t.Run(name, func(t *testing.T) { threeRestores(t, documentDB, putBack) })
		}
	})
}

func threeRestores(t *testing.T, documentDB, putBack bool) {
	t.Helper()
	o := newPgOpened(t, documentDB)
	o.probeErrs = []error{errInjectedStop}
	jobs := []domain.RestoreJob{restoreAsJob(o, "job-1", decDay(12, 0), decDay(12, 12))}
	o.pass(context.Background())
	requirePgRunning(t, o)
	born := []time.Time{decDay(12, 2), decDay(15, 3)}
	if putBack {
		o.replaceErrs, o.probeErrs = []error{errors.New("never became ready")}, []error{errInjectedStop}
		born = append(born, decDay(15, 10))
	}
	jobs = append(jobs, restoreAsJob(o, "job-2", decDay(15, 0), decDay(15, 12)))
	o.pass(context.Background())
	requirePgRunning(t, o)
	o.replaceErrs, o.probeErrs = []error{notReplaced(errInjectedStop), errInjectedStop}, nil
	jobs = append(jobs, endedJob("job-3", notPutBackReason, decDay(18, 0), decDay(18, 12)))
	born = append(born, decDay(18, 3))
	row := stopRowOf(t, o.inPlaceWorld)
	// The pass wrote its own clock; the jobs here are on the test's day.
	finished := map[string]time.Time{}
	for id := range finishedRestores(row.RollbackLog) {
		finished[id] = decDay(15, 13)
	}
	want := []string{"job-1", "job-2"}
	if got := slices.Sorted(maps.Keys(finished)); !slices.Equal(got, want) {
		t.Fatalf("finished %v, records %s", got, row.RollbackLog)
	}
	log := finishedLog(t, finished)
	refused := []time.Time{decDay(18, 5)}
	if putBack {
		refused = append(refused, decDay(15, 5))
	}
	requireTimes(t, func(at time.Time) error {
		return askTime(t, domain.StatusRestoring, log, jobs, at, born...)
	}, []time.Time{decDay(12, 30), decDay(14, 59), decDay(17, 0)}, refused)
}

// A run that closes its project says so in the same write: a server that stops before the job is ended, and is
// therefore failed, takes nothing back.
func TestARunThatClosesItsProjectRecordsItsJob(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		o := newPgOpened(t, documentDB)
		restoreAsJob(o, "job-1", decDay(12, 0), decDay(12, 12))
		row := stopRowOf(t, o.inPlaceWorld)
		if _, ok := finishedRestores(row.RollbackLog)["job-1"]; !ok || openingRecorded(row) {
			t.Fatalf("records %s", row.RollbackLog)
		}
	})
}

// refusingRecordOf refuses the writes of the row that says job is opening, while on.
type refusingRecordOf struct {
	storage.InstanceStore
	job string
	on  *bool
}

func (s refusingRecordOf) UpdateIfStatus(inst *domain.DatabaseInstance, status string) error {
	if job, _ := openingJob(inst.RollbackLog); *s.on && job == s.job {
		return errInjectedStop
	}
	return s.InstanceStore.UpdateIfStatus(inst, status)
}

// The put back opens without its record when that cannot be written; it is written once the database takes it,
// and names the job.
func TestAPutBackWhoseRecordWasFirstRefusedStillNamesItsJob(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		o := newPgOpened(t, documentDB)
		on := true
		o.restorer.instances = refusingRecordOf{o.instances, "job-1", &on}
		o.kube.onOpening = func() { on = false }
		o.replaceErrs, o.probeErrs = []error{errors.New("never became ready")}, []error{errInjectedStop}
		restoreAsJob(o, "job-1", decDay(12, 0), decDay(12, 12))
		o.pass(context.Background())
		requirePgRunning(t, o)
		log := stopRowOf(t, o.inPlaceWorld).RollbackLog
		if _, ok := finishedRestores(log)["job-1"]; !ok || restoreSteps(o.inPlaceWorld, "replace") != 2 {
			t.Errorf("records %s", log)
		}
	})
}

// The record and the running status are one write: refused, the project stays stopped and the next pass does
// both. A second pass adds nothing.
func TestThePassWritesTheRecordWithTheStatusOrNeither(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		o := newPgOpened(t, documentDB)
		o.probeErrs = []error{errInjectedStop}
		restoreAsJob(o, "job-1", decDay(12, 0), decDay(12, 12))
		stopped := stopRowOf(t, o.inPlaceWorld)
		on := true
		store := o.instances
		o.instances = refusingRuns{store, &on}
		o.pass(context.Background())
		if row := stopRowOf(t, o.inPlaceWorld); row.RollbackLog != stopped.RollbackLog || row.Status != stopped.Status {
			t.Fatalf("project %s, records %s", row.Status, row.RollbackLog)
		}
		on = false
		o.pass(context.Background())
		requirePgRunning(t, o)
		once := stopRowOf(t, o.inPlaceWorld).RollbackLog
		o.pass(context.Background())
		if again := stopRowOf(t, o.inPlaceWorld).RollbackLog; len(finishedRestores(once)) != 1 || again != once {
			t.Errorf("records %s then %s", once, again)
		}
	})
}

type refusingRuns struct {
	storage.InstanceStore
	on *bool
}

func (s refusingRuns) UpdateRestoreRun(inst *domain.DatabaseInstance, step, log string) error {
	if *s.on {
		return errInjectedStop
	}
	return s.InstanceStore.UpdateRestoreRun(inst, step, log)
}

// Our server stops around the write that opens: the row it leaves names the job, and so does the pass.
func TestThePassRecordsTheJobOfARunWhoseServerStopped(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		o := newPgOpened(t, documentDB)
		var atTheWrite *domain.DatabaseInstance
		o.kube.onOpening = func() { atTheWrite = stopRowOf(t, o.inPlaceWorld).Clone() }
		restoreAsJob(o, "job-1", decDay(12, 0), decDay(12, 12))
		died := newPgOpened(t, documentDB)
		if err := died.instances.Update(atTheWrite); err != nil {
			t.Fatal(err)
		}
		died.pass(context.Background())
		requirePgRunning(t, died)
		if log := stopRowOf(t, died.inPlaceWorld).RollbackLog; len(finishedRestores(log)) != 1 {
			t.Errorf("records %s", log)
		}
	})
}

// MySQL's opening record names no job; the finished record names the one that opened, so that job stays as it
// was read after later restores. No MySQL restore to a time reads it.
func TestAMySQLProjectRecordsWhichJobItRanOn(t *testing.T) {
	o := newOpenedLab(t)
	row := stopRowOf(t, o.inPlaceWorld)
	row.DBType = domain.MySQL
	if err := o.instances.Update(row); err != nil {
		t.Fatal(err)
	}
	o.probeErrs = []error{errInjectedStop}
	ctx, _ := asJob("job-1")
	_ = o.restore(ctx)
	stopped := requireStoppedOpen(t, o)
	if job, recorded := openingJob(stopped.RollbackLog); !recorded || job != "" {
		t.Fatalf("records %s", stopped.RollbackLog)
	}
	o.recovery().RecoverInterruptedInPlaceRestores(context.Background())
	requireRunning(t, o)
	if log := stopRowOf(t, o.inPlaceWorld).RollbackLog; finishedAs(log, "job-1") != finishedRestored {
		t.Errorf("records %s", log)
	}
}

func TestARestoreJobNamesItselfToItsSteps(t *testing.T) {
	clock := &movableClock{t: time.Unix(1_000_000, 0)}
	jobs := newOwnedJobs(clock.now)
	orch := ownedOrchestrator(jobs, "replica-a", clock)
	named := make(chan string, 1)
	orch.SetSteps([]RestoreStep{{Name: "one", Run: func(ctx context.Context, _ *domain.RestoreJob) error {
		named <- restoreJobOf(ctx)
		return nil
	}}})
	job := startedJob(t, orch)
	if got := <-named; got != job.ID || got == "" {
		t.Errorf("steps were told %q, job %q", got, job.ID)
	}
	waitForJobStatus(t, jobs, "src", job.ID, domain.RestoreStatusCompleted)
}
