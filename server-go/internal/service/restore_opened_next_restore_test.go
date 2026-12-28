package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1395: what one restore opened says nothing of the next one, and a job stays what it was read as.

func logWhatIsSaid(t *testing.T, o pgOpened, d deadRun, id string) (string, string) {
	t.Helper()
	row := stopRowOf(t, o.inPlaceWorld)
	job := d.read(t, id)
	return row.FailureReason, job.FailureReason
}

type replacingHook struct {
	pgFinishing
	during func()
}

func (r replacingHook) ReplaceDatabase(ctx context.Context, i *domain.DatabaseInstance, tg map[string]interface{}) error {
	r.during()
	return r.pgFinishing.ReplaceDatabase(ctx, i, tg)
}

func TestARestoreThatDiesBeforeTheReplaceIsNotSaidToMayBeOpen(t *testing.T) {
	for _, at := range []string{"stop-replication", "replay"} {
		for name, completed := range map[string]bool{"after a completed restore": true, "first restore": false} {
			t.Run(at+"/"+name, func(t *testing.T) { requireNotSaidToMayBeOpen(t, at, completed) })
		}
	}
}

func requireNotSaidToMayBeOpen(t *testing.T, at string, completed bool) {
	t.Helper()
	o := newPgOpened(t, false)
	if completed {
		ctx, _ := asJob("job-0")
		if err := o.restore(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var left *domain.DatabaseInstance
	take := func() { left = stopRowOf(t, o.inPlaceWorld).Clone() }
	var cluster InPlaceCluster = o.cluster()
	if at == "stop-replication" {
		o.onStopReplication = take
	} else {
		cluster = replacingHook{o.cluster().(pgFinishing), take}
	}
	ctx, _ := asJob("job-1")
	_ = o.restorer.Restore(ctx, cluster, "proj-a", restoreAt())
	o.onStopReplication = nil
	after, d := afterRestart(t, false, left, at == "stop-replication")
	after.pass(context.Background())
	d.sweep(t)
	for range 5 {
		after.pass(context.Background())
	}
	said, _ := logWhatIsSaid(t, after, d, "job-1")
	if strings.HasPrefix(said, RestoreOpeningUnknownReason) {
		t.Errorf("nothing was opened, yet the project says not to restore again; checked by the pass: %v",
			openingLeft(stopRowOf(t, after.inPlaceWorld)))
	}
}

// The write that puts the project at the replacing step carries the record, so one refused replaces nothing.
func TestARefusedReplacingWriteReplacesNothing(t *testing.T) {
	o := newPgOpened(t, false)
	ctx, _ := asJob("job-0")
	if err := o.restore(ctx); err != nil {
		t.Fatal(err)
	}
	o.restorer.after = immediately
	o.restorer.instances = &refusingRows{InstanceStore: o.instances, refuse: func(i *domain.DatabaseInstance) bool {
		return i.CurrentStep == domain.RestoreStepReplacing
	}}
	replaced := false
	cluster := replacingHook{o.cluster().(pgFinishing), func() { replaced = true }}
	ctx, _ = asJob("job-1")
	if err := o.restorer.Restore(ctx, cluster, "proj-a", restoreAt()); err == nil || replaced {
		t.Fatalf("Restore = %v, replaced %v", err, replaced)
	}
	if row := stopRowOf(t, o.inPlaceWorld); strings.HasPrefix(row.FailureReason, RestoreOpeningUnknownReason) {
		t.Fatalf("project says %q", row.FailureReason)
	}
}

// The copy is put back over a database whose opening is on record: a refused removal is tried again.
func TestTheRecordIsRemovedBeforeTheCopyIsPutBackThoughAWriteIsRefused(t *testing.T) {
	w, r := newInPlaceWorld(t, inPlaceProject())
	r.after = immediately
	w.probeErrs = []error{errInjectedStop}
	refused := false
	r.instances = &refusingRows{InstanceStore: w.instances, refuse: func(i *domain.DatabaseInstance) bool {
		_, recorded := openedByRecord(i.RollbackLog)
		_, stored := openedByRecord(stopRowOf(t, w).RollbackLog)
		once := !refused && stored && !recorded && i.CurrentStep == domain.RestoreStepReplacing
		refused = refused || once
		return once
	}}
	var during []*domain.DatabaseInstance
	cluster := &replaceHook{inPlaceWorld: w, during: func() { during = append(during, stopRowOf(t, w).Clone()) }}
	ctx, _ := asJob("job-1")
	_ = r.Restore(ctx, cluster, "proj-a", restoreAt())
	if !refused || len(during) != 2 || openingMayHaveHappened(during[1]) {
		t.Fatalf("refused %v, %d replaces, records %s", refused, len(during), during[len(during)-1].RollbackLog)
	}
}

// The run is alive, only its lease is gone; the pass reads the database shut just before the opening lands.
func TestALiveRunThatOpensAfterThePassReadShutStillCompletes(t *testing.T) {
	o := newPgOpened(t, false)
	var between string
	o.kube.onOpening = func() {
		o.kube.onOpening = nil
		o.loseLease()
		o.pass(context.Background())
		between = stopRowOf(t, o.inPlaceWorld).FailureReason
	}
	ctx, _ := asJob("job-1")
	err := o.restore(ctx)
	row := stopRowOf(t, o.inPlaceWorld)
	t.Logf("between %q\nrun answered %v\nproject %s %q shut=%v", between, err, row.Status, row.FailureReason, o.shut())
	if !strings.HasPrefix(between, RestoreNotOpenedReason) {
		t.Fatalf("the pass did not read it shut: %q", between)
	}
	if !o.shut() && row.Status != string(domain.StatusActive) {
		t.Errorf("open database, project says %q", row.FailureReason)
	}
	if err != nil {
		t.Errorf("a restore that worked ends its job as failed: %s", publicRestoreFailure(err))
	}
}

type secondCopy struct{ pgFinishing }

func (secondCopy) TakeSafetyBackup(context.Context, *domain.DatabaseInstance) (string, error) {
	return "safety-2", nil
}

// A restore of a stopped project: safety-1 is from before the first restore, safety-2 from just before this one.
func TestTheCopyOfThisRestoreIsNamedForAStoppedProject(t *testing.T) {
	for name, landed := range map[string]bool{"opened": true, "shut": false} {
		t.Run(name, func(t *testing.T) { requireNewestCopyNamed(t, landed) })
	}
}

func requireNewestCopyNamed(t *testing.T, landed bool) {
	t.Helper()
	o := newPgOpened(t, false)
	p := stopRowOf(t, o.inPlaceWorld).Clone()
	p.Status, p.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	p.FailureReason = "this restore has not succeeded; the data from just before it is in backup safety-1"
	if err := o.instances.Update(p); err != nil {
		t.Fatal(err)
	}
	var left *domain.DatabaseInstance
	o.kube.onOpening = func() { left = stopRowOf(t, o.inPlaceWorld).Clone() }
	ctx, _ := asJob("job-1")
	err := o.restorer.Restore(ctx, secondCopy{o.cluster().(pgFinishing)}, "proj-a", restoreAt())
	if left == nil {
		t.Fatal(err)
	}
	after, d := afterRestart(t, false, left, landed)
	d.sweep(t)
	if !landed {
		after.pass(context.Background())
	}
	if said, _ := logWhatIsSaid(t, after, d, "job-1"); !strings.Contains(said, "safety-2") {
		t.Errorf("the backup from just before this restore is safety-2; the project says %q", said)
	}
}

// job-1 is read as completed; then the customer restores once more, which works.
func TestACompletedPostgresJobStaysCompletedAfterTheNextRestore(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		left := pgDiedAt(t, documentDB, "job-1", 1, nil)
		o, d := afterRestart(t, documentDB, left, true)
		d.sweep(t)
		o.pass(context.Background())
		wantJob(t, d.read(t, "job-1"), domain.RestoreStatusCompleted, "")
		ctx, _ := asJob("job-2")
		if err := o.restore(ctx); err != nil {
			t.Fatal(err)
		}
		wantJob(t, d.read(t, "job-1"), domain.RestoreStatusCompleted, "")
	})
}

func TestACopyPutBackStaysPutBackAfterTheNextRestore(t *testing.T) {
	left := pgDiedAt(t, false, "job-1", 1, func(o pgOpened) { o.replaceErrs = []error{errInjectedStop} })
	o, d := afterRestart(t, false, left, true)
	d.sweep(t)
	o.pass(context.Background())
	ctx, _ := asJob("job-2")
	if err := o.restore(ctx); err != nil {
		t.Fatal(err)
	}
	wantJob(t, d.read(t, "job-1"), domain.RestoreStatusFailed, restorePutBackRunningReason)
}

func TestAMySQLJobStaysCompletedAfterTheNextRestore(t *testing.T) {
	for name, dbType := range map[string]domain.DatabaseType{"named mysql": domain.MySQL, "as the lab has it": ""} {
		t.Run(name, func(t *testing.T) { requireMySQLJobStaysCompleted(t, dbType) })
	}
}

func requireMySQLJobStaysCompleted(t *testing.T, dbType domain.DatabaseType) {
	t.Helper()
	first := newOpenedLab(t)
	if dbType != "" {
		p := stopRowOf(t, first.inPlaceWorld).Clone()
		p.DBType = dbType
		if err := first.instances.Update(p); err != nil {
			t.Fatal(err)
		}
	}
	var left *domain.DatabaseInstance
	first.kube.onOpening = func() { left = stopRowOf(t, first.inPlaceWorld).Clone() }
	ctx, _ := asJob("job-1")
	if err := first.restore(ctx); err != nil {
		t.Fatal(err)
	}
	o := newOpenedLab(t)
	o.lab.mock.CRDs[sourceClusterKey] = first.lab.mock.CRDs[sourceClusterKey]
	if err := o.instances.Update(left); err != nil {
		t.Fatal(err)
	}
	d := newDeadRun(t, o.instances, "job-1")
	d.sweep(t)
	o.recovery().RecoverInterruptedInPlaceRestores(context.Background())
	requireRunning(t, o)
	wantJob(t, d.read(t, "job-1"), domain.RestoreStatusCompleted, "")
	ctx, _ = asJob("job-2")
	if err := o.restore(ctx); err != nil {
		t.Fatal(err)
	}
	wantJob(t, d.read(t, "job-1"), domain.RestoreStatusCompleted, "")
}

// A single host never checks it later, so a stale record is not taken back there either.
func TestASingleHostRestoreThatDiesBeforeTheReplaceIsNotSaidToMayBeOpen(t *testing.T) {
	w, r := newInPlaceWorld(t, inPlaceProject())
	ctx, _ := asJob("job-0")
	if err := r.Restore(ctx, w, "proj-a", restoreAt()); err != nil {
		t.Fatal(err)
	}
	var left *domain.DatabaseInstance
	w.onStopReplication = func() { left = stopRowOf(t, w).Clone() }
	ctx, _ = asJob("job-1")
	_ = r.Restore(ctx, w, "proj-a", restoreAt())
	w.onStopReplication = nil
	if err := w.instances.Update(left); err != nil {
		t.Fatal(err)
	}
	recoveryOf(w, w).RecoverInterruptedInPlaceRestores(context.Background())
	if openingMayHaveHappened(left) {
		t.Errorf("project says %q", stopRowOf(t, w).FailureReason)
	}
}

// A job that warned against a restore never comes to ask for one.
func TestAJobThatSaidNotToRestoreAgainNeverAsksForItAfterTheNextRestore(t *testing.T) {
	w, r := newInPlaceWorld(t, inPlaceProject())
	var left *domain.DatabaseInstance
	admitted := &admitHook{inPlaceWorld: w, before: func() { left = stopRowOf(t, w).Clone() }}
	ctx, _ := asJob("job-1")
	if err := r.Restore(ctx, admitted, "proj-a", restoreAt()); err != nil || left == nil {
		t.Fatal(err)
	}
	if err := w.instances.Update(left); err != nil {
		t.Fatal(err)
	}
	recoveryOf(w, w).RecoverInterruptedInPlaceRestores(context.Background())
	d := newDeadRun(t, w.instances, "job-1")
	d.sweep(t)
	ctx, _ = asJob("job-2")
	if err := r.Restore(ctx, w, "proj-a", restoreAt()); err != nil {
		t.Fatal(err)
	}
	wantJob(t, d.read(t, "job-1"), domain.RestoreStatusFailed, RestoreOpeningUnknownReason)
}

func TestThePassAndTheSweepAtOnceEndAnOpenedRestoreTheSame(t *testing.T) {
	left := pgDiedAt(t, false, "job-1", 1, nil)
	o, d := afterRestart(t, false, left, true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		o.pass(context.Background())
	}()
	d.sweep(t)
	<-done
	o.pass(context.Background())
	requirePgRunning(t, o)
	wantJob(t, d.read(t, "job-1"), domain.RestoreStatusCompleted, "")
}

type countedCopies struct {
	pgFinishing
	taken *int
}

func (c countedCopies) TakeSafetyBackup(context.Context, *domain.DatabaseInstance) (string, error) {
	*c.taken++
	return fmt.Sprintf("safety-%d", *c.taken), nil
}

// Neither restore could be proved. The first copy holds the data from before everything: it stays named beside the
// newest one, also once the pass or a dead server wrote the sentence.
func TestTheFirstCopyStaysNamedAfterASecondRestoreThatIsNotProved(t *testing.T) {
	forEachPgType(t, func(t *testing.T, documentDB bool) {
		o := newPgOpened(t, documentDB)
		taken := 0
		restore := func() string {
			o.probeErrs = []error{errInjectedStop}
			ctx, _ := asJob("job-1")
			_ = o.restorer.Restore(ctx, countedCopies{o.cluster().(pgFinishing), &taken}, "proj-a", restoreAt())
			return stopRowOf(t, o.inPlaceWorld).FailureReason
		}
		if first := restore(); first != fmt.Sprintf(RestoreOpenedUncheckedFormat, "safety-1") {
			t.Fatalf("after the first: %q", first)
		}
		second := restore()
		if want := fmt.Sprintf(RestoreOpenedUncheckedFormat, "safety-1") + fmt.Sprintf(RestoreAlsoCopiedFormat, "safety-2"); second != want {
			t.Fatalf("after the second: %q", second)
		}
		row := stopRowOf(t, o.inPlaceWorld)
		for _, said := range []string{interruptedOpeningReason(row), shutAfterAllReason(row)} {
			if !strings.Contains(said, "just before this restore is in backup safety-1") || !strings.HasSuffix(said, "before this try is in backup safety-2") {
				t.Errorf("a later sentence: %q", said)
			}
		}
		if third := restore(); !strings.Contains(third, "safety-1") || !strings.Contains(third, "safety-3") {
			t.Errorf("after the third: %q", third)
		}
	})
}

// The first database was never opened, so the second restore had nothing to copy: the only copy there is stays named.
func TestTheOnlyCopyStaysNamedOverADatabaseThatNeverOpened(t *testing.T) {
	o := newPgOpened(t, false)
	p := stopRowOf(t, o.inPlaceWorld).Clone()
	p.Status, p.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	p.FailureReason = fmt.Sprintf(RestoreNotOpenedFormat, "safety-1")
	if err := o.instances.Update(p); err != nil {
		t.Fatal(err)
	}
	err := o.restorer.stopOpened(context.Background(), p, nil, RestoreOpenedUncheckedFormat, errOpenedUnfinished)
	if row := stopRowOf(t, o.inPlaceWorld); row.FailureReason != fmt.Sprintf(RestoreOpenedUncheckedFormat, "safety-1") {
		t.Errorf("%q (%v)", row.FailureReason, err)
	}
}

// What was put back is the newest copy, so that sentence names this one alone.
func TestACopyPutBackAndNotProvedNamesTheCopyThatWasPutBack(t *testing.T) {
	o := newPgOpened(t, false)
	p := stopRowOf(t, o.inPlaceWorld).Clone()
	p.Status, p.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	p.FailureReason = fmt.Sprintf(RestoreHeldFormat, "safety-1") + fmt.Sprintf(RestoreAlsoCopiedFormat, "safety-2")
	if err := o.instances.Update(p); err != nil {
		t.Fatal(err)
	}
	_ = o.restorer.stopOpened(context.Background(), p, &safetyBackup{id: "safety-2"}, RestorePutBackUncheckedFormat, errOpenedUnfinished)
	if row := stopRowOf(t, o.inPlaceWorld); row.FailureReason != fmt.Sprintf(RestorePutBackUncheckedFormat, "safety-2") {
		t.Errorf("%q", row.FailureReason)
	}
}

// failsAfterRemoving takes its own copy, replaces the database and then fails.
type failsAfterRemoving struct{ secondCopy }

func (r failsAfterRemoving) ReplaceDatabase(ctx context.Context, i *domain.DatabaseInstance, target map[string]interface{}) error {
	_ = r.secondCopy.ReplaceDatabase(ctx, i, target)
	return errInjectedStop
}

// diesInReplay lets the caller keep the row a server leaves where it stops during the replace.
type diesInReplay struct {
	secondCopy
	die func()
}

func (r diesInReplay) ReplaceDatabase(ctx context.Context, i *domain.DatabaseInstance, target map[string]interface{}) error {
	r.die()
	return r.secondCopy.ReplaceDatabase(ctx, i, target)
}

// refusesReplace keeps the row as it stands at the replace, and replaces nothing.
type refusesReplace struct {
	secondCopy
	seen func()
}

func (r refusesReplace) ReplaceDatabase(context.Context, *domain.DatabaseInstance, map[string]interface{}) error {
	r.seen()
	return errInjectedStop
}

// noDatabaseLeft answers that the cluster has none, so there is nothing to copy.
type noDatabaseLeft struct{ refusesReplace }

func (noDatabaseLeft) DatabaseIdentity(context.Context, *domain.DatabaseInstance) (string, bool, error) {
	return "", false, nil
}

// requireOnlyCopiesNamed is a page of a project whose database was removed since an earlier restore: it names both
// copies and repeats nothing that restore promised of the database it opened.
func requireOnlyCopiesNamed(t *testing.T, said, first string) {
	t.Helper()
	for _, promise := range []string{"do not need to restore", "Do not restore again", "starts by itself", "put your data in place", "may already be in use"} {
		if strings.Contains(said, promise) {
			t.Errorf("an earlier promise stands: %q", said)
		}
	}
	for _, copied := range []string{first, "safety-2"} {
		if !strings.Contains(said, copied) {
			t.Errorf("%q does not name %s", said, copied)
		}
	}
}

// openedUnproved is a project an earlier restore left open and not proved, and the copy that restore took.
func openedUnproved(t *testing.T) (pgOpened, string) {
	t.Helper()
	o := newPgOpened(t, false)
	o.probeErrs = []error{errInjectedStop}
	ctx, _ := asJob("job-0")
	_ = o.restorer.Restore(ctx, o.cluster(), "proj-a", restoreAt())
	first := firstNamedBackup(stopRowOf(t, o.inPlaceWorld).FailureReason)
	if first == "" || !strings.Contains(stopRowOf(t, o.inPlaceWorld).FailureReason, "do not need to restore") {
		t.Fatalf("%q", stopRowOf(t, o.inPlaceWorld).FailureReason)
	}
	return o, first
}

func TestASecondRestoreThatFailsLeavesNoPromiseOfTheRemovedDatabase(t *testing.T) {
	o, first := openedUnproved(t)
	ctx, _ := asJob("job-1")
	err := o.restorer.Restore(ctx, failsAfterRemoving{secondCopy{o.cluster().(pgFinishing)}}, "proj-a", restoreAt())
	requireOnlyCopiesNamed(t, stopRowOf(t, o.inPlaceWorld).FailureReason, first)
	requireOnlyCopiesNamed(t, publicRestoreFailure(err), first)
	ctx, _ = asJob("job-2")
	if err := o.restore(ctx); err != nil || stopRowOf(t, o.inPlaceWorld).Status != string(domain.StatusActive) {
		t.Fatalf("restoring again from the named copy: %v", err)
	}
}

func TestASecondRestoreThatDiesInTheReplayLeavesNoPromiseOfTheRemovedDatabase(t *testing.T) {
	for _, cluster := range []string{"shut", "gone"} {
		t.Run(cluster, func(t *testing.T) {
			o, first := openedUnproved(t)
			var left *domain.DatabaseInstance
			ctx, _ := asJob("job-1")
			_ = o.restorer.Restore(ctx, diesInReplay{secondCopy{o.cluster().(pgFinishing)},
				func() { left = stopRowOf(t, o.inPlaceWorld).Clone() }}, "proj-a", restoreAt())
			if left == nil {
				t.Fatal("the replace was not reached")
			}
			after, _ := afterRestart(t, false, left, false)
			if cluster == "gone" {
				delete(after.mock.CRDs, srcCluster)
			}
			for range 3 {
				after.pass(context.Background())
			}
			requireOnlyCopiesNamed(t, stopRowOf(t, after.inPlaceWorld).FailureReason, first)
		})
	}
}

// onHost is a single host whose restore takes a second copy, and can stop the server at the replace or the opening.
type onHost struct {
	*inPlaceWorld
	copied               string
	atReplace, atOpening func()
}

func (h onHost) TakeSafetyBackup(context.Context, *domain.DatabaseInstance) (string, error) {
	return h.copied, nil
}

func (h onHost) ReplaceDatabase(ctx context.Context, i *domain.DatabaseInstance, target map[string]interface{}) error {
	if h.atReplace != nil {
		h.atReplace()
	}
	return h.inPlaceWorld.ReplaceDatabase(ctx, i, target)
}

func (h onHost) AdmitCustomers(ctx context.Context, i *domain.DatabaseInstance) error {
	if h.atOpening != nil {
		h.atOpening()
	}
	return h.inPlaceWorld.AdmitCustomers(ctx, i)
}

// A single host that died while opening says not to restore again. Restored all the same and dead in the replay of
// that one, it says so no longer.
func TestASingleHostSecondRestoreThatDiesInTheReplayNamesOnlyTheCopies(t *testing.T) {
	w, r := newInPlaceWorld(t, inPlaceProject())
	var left *domain.DatabaseInstance
	restart := func(c InPlaceCluster, id string) string {
		left = nil
		ctx, _ := asJob(id)
		_ = r.Restore(ctx, c, "proj-a", restoreAt())
		if left == nil {
			t.Fatalf("%s did not get there", id)
		}
		if err := w.instances.Update(left); err != nil {
			t.Fatal(err)
		}
		recoveryOf(w, w).RecoverInterruptedInPlaceRestores(context.Background())
		return stopRowOf(t, w).FailureReason
	}
	die := func() { left = stopRowOf(t, w).Clone() }
	said := restart(onHost{inPlaceWorld: w, copied: "safety-1", atOpening: die}, "job-0")
	if !strings.Contains(said, "Do not restore again") {
		t.Fatalf("%q", said)
	}
	first := firstNamedBackup(said)
	requireOnlyCopiesNamed(t, restart(onHost{inPlaceWorld: w, copied: "safety-2", atReplace: die}, "job-1"), first)
}

// A stopped project with no database left to copy takes the same step, and keeps only the names.
func TestARestoreWithNothingToCopyKeepsOnlyTheNamesOfTheEarlierOne(t *testing.T) {
	o, first := openedUnproved(t)
	var left *domain.DatabaseInstance
	ctx, _ := asJob("job-1")
	_ = o.restorer.Restore(ctx, noDatabaseLeft{refusesReplace{secondCopy{o.cluster().(pgFinishing)},
		func() { left = stopRowOf(t, o.inPlaceWorld).Clone() }}}, "proj-a", restoreAt())
	if left == nil {
		t.Fatal("the replace was not reached")
	}
	if said := left.FailureReason; said != fmt.Sprintf(RestoreHeldFormat, first) {
		t.Fatalf("%q", said)
	}
	if value, _ := openedByRecord(left.RollbackLog); value != nothingOpened {
		t.Fatalf("who opened reads %q over an earlier opening", value)
	}
}

// A copy put back that stayed shut is named alone: the older copy is not what was put back.
func TestAPutBackThatStayedShutNamesOnlyTheNewestCopy(t *testing.T) {
	log, _ := withRestoreCopy("", "safety-1", restoreCopyBefore, time.Unix(3000000, 0))
	log, _ = withRestoreCopy(log, "safety-2", restoreCopyBefore, time.Unix(3000060, 0))
	log, _ = withOpenedRecord(log, "job-1"+putBackMark)
	row := &domain.DatabaseInstance{RollbackLog: log,
		FailureReason: fmt.Sprintf(RestoreHeldFormat, "safety-1") + fmt.Sprintf(RestoreAlsoCopiedFormat, "safety-2")}
	if said, want := shutAfterAllReason(row), fmt.Sprintf(RestorePutBackNotOpenedFormat, "safety-2"); said != want {
		t.Fatalf("%q, want %q", said, want)
	}
}

// An older server reads the time of a finished record as everything after the job, so the record holds those two
// only and what the project ran on has a record of its own.
func TestAFinishedRecordKeepsTheTwoFieldsAnOlderServerReads(t *testing.T) {
	at := decDay(12, 13)
	for value, want := range map[string]string{"job-1": finishedRestored, "job-1" + putBackMark: finishedPutBack} {
		opening, _ := withOpeningBy("", "job-1")
		log, _ := withOpenedRecord(opening, value)
		log, err := withRunning(log, at)
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range parseRollbackLog(log) {
			if isFinishedRecord(record) && record.ForFailure != "job-1 "+at.Format(time.RFC3339) {
				t.Errorf("an older server cannot read %q", record.ForFailure)
			}
		}
		if got := finishedAs(log, "job-1"); got != want || !finishedRestores(log)["job-1"].Equal(at) {
			t.Errorf("%s: ran on %q", value, got)
		}
	}
}

// What the project ran on goes when its finished record does, and a record with none, as an older server leaves
// them, says nothing.
func TestWhatARestoreRanOnIsKeptOnlyBesideItsFinishedRecord(t *testing.T) {
	log := ""
	for i := range restoreCopiesKept + 2 {
		job := fmt.Sprintf("job-%d", i)
		opening, _ := withOpeningBy(log, job)
		opened, _ := withOpenedRecord(opening, job)
		log, _ = withRunning(opened, decDay(12, i%60))
	}
	if finishedAs(log, "job-0") != "" || finishedAs(log, fmt.Sprintf("job-%d", restoreCopiesKept+1)) != finishedRestored {
		t.Fatalf("%s", log)
	}
	if records := len(parseRollbackLog(log)); records > 2*restoreCopiesKept+1 {
		t.Fatalf("%d records kept", records)
	}
	older := `[{"name":"restore-finished","ok":true,"forFailure":"job-1 2026-12-17T12:13:00Z"}]`
	if finishedAs(older, "job-1") != "" || finishedRestores(older)["job-1"].IsZero() {
		t.Fatal("an older server's record is not read as it was")
	}
}
