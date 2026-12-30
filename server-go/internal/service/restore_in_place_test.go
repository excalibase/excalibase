package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// inPlaceWorld records every call an in-place restore makes, in order, so a
// test can read the sequence back.
type inPlaceWorld struct {
	mu    sync.Mutex
	calls []string

	instances storage.InstanceStore
	released  bool

	holdErr   error
	targetErr error
	backupErr error
	// safetyTargetErr fails resolving the safety backup as a target.
	safetyTargetErr error
	replaceErrs     []error // one per ReplaceDatabase call, in order
	expendable      []bool  // of each call: whether its newest WAL may be given up
	// firewallWait answers WaitHostFirewall, which a rollback after a refusal asks first.
	firewallWait error
	probeErrs    []error
	// One-shot failures of the project-side steps, by step name.
	failOnce     map[string]error
	targets      []map[string]interface{}
	statusesSeen []string
	// The write stop (EXC-1219): what fails, and whether writes are stopped now.
	stopErr    error
	resumeErrs []error
	stopped    bool
	onStop     func(context.Context)
	// Run as the safety backup is taken and as replication is stopped.
	onBackup, onStopReplication, onRestartReplication func()
	// leaseHeld is another run holding the project's lease; held is this run holding its own.
	leaseHeld, held bool
	// claimErrs fail that many asks for the lease.
	claimErrs int
}

// loseLease is the platform database dropping the session that held this run's lease.
func (w *inPlaceWorld) loseLease() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.held = false
}

func (w *inPlaceWorld) hold(held bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.held = held
}

func (w *inPlaceWorld) StopWrites(ctx context.Context, _ *domain.DatabaseInstance) error {
	w.record("stop-writes")
	if w.onStop != nil {
		w.onStop(ctx)
	}
	// A stop that fails half way may already have stopped them.
	w.stopped = true
	return w.stopErr
}

func (w *inPlaceWorld) Claim(context.Context, string, ProjectOperation) (func(), bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.claimErrs > 0 {
		w.claimErrs--
		return nil, false, errInjectedStop
	}
	return func() {}, !w.leaseHeld && !w.held, nil
}

func (w *inPlaceWorld) ResumeWrites(context.Context, *domain.DatabaseInstance) error {
	w.record("resume-writes")
	if len(w.resumeErrs) > 0 {
		err := w.resumeErrs[0]
		w.resumeErrs = w.resumeErrs[1:]
		if err != nil {
			return err
		}
	}
	w.stopped = false
	return nil
}

func (w *inPlaceWorld) record(call string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, call)
}

func (w *inPlaceWorld) HoldForInPlaceRestore(ctx context.Context, projectID string) (*domain.DatabaseInstance, func(), error) {
	w.record("hold")
	if w.holdErr != nil {
		return nil, nil, w.holdErr
	}
	inst, err := w.instances.FindByProjectID(projectID)
	if err != nil {
		return nil, nil, err
	}
	w.hold(true)
	noteLease(ctx, func(context.Context) bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.held
	})
	return inst, func() { w.released = true; w.hold(false) }, nil
}

func (w *inPlaceWorld) step(name string) error {
	w.record(name)
	w.mu.Lock()
	defer w.mu.Unlock()
	err := w.failOnce[name]
	delete(w.failOnce, name)
	return err
}

func (w *inPlaceWorld) StopReplication(context.Context, *domain.DatabaseInstance) error {
	if w.onStopReplication != nil {
		w.onStopReplication()
	}
	return w.step("stop-replication")
}

func (w *inPlaceWorld) RestartReplication(context.Context, *domain.DatabaseInstance) error {
	if w.onRestartReplication != nil {
		w.onRestartReplication()
	}
	return w.step("restart-replication")
}

func (w *inPlaceWorld) ReapplyAccess(context.Context, *domain.DatabaseInstance) error {
	return w.step("reapply-credentials")
}

func (w *inPlaceWorld) EndAppSignIns(context.Context, *domain.DatabaseInstance) error { return nil }

func (w *inPlaceWorld) AnnounceDatabaseReplaced(context.Context, string) { w.record("announce") }

func (w *inPlaceWorld) InPlaceRecoveryTarget(_ context.Context, _ *domain.DatabaseInstance, req domain.RestoreRequest) (map[string]interface{}, error) {
	if req.BackupID != "" {
		w.record("target:" + req.BackupID)
		if w.safetyTargetErr != nil {
			return nil, w.safetyTargetErr
		}
		return map[string]interface{}{"backupID": req.BackupID, "targetImmediate": true}, nil
	}
	w.record("target")
	if w.targetErr != nil {
		return nil, w.targetErr
	}
	return map[string]interface{}{"targetTime": "2026-10-07T12:00:00Z"}, nil
}

func (w *inPlaceWorld) TakeSafetyBackup(context.Context, *domain.DatabaseInstance) (string, error) {
	w.record("safety-backup")
	if w.onBackup != nil {
		w.onBackup()
	}
	if w.backupErr != nil {
		return "", w.backupErr
	}
	return "safety-1", nil
}

// AdmitCustomers: this cluster shuts nothing; shutUntilAdmitted is the one that does.
func (w *inPlaceWorld) AdmitCustomers(context.Context, *domain.DatabaseInstance) error { return nil }

func (w *inPlaceWorld) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	w.record("replace")
	w.mu.Lock()
	w.targets = append(w.targets, target)
	w.expendable = append(w.expendable, lastWALExpendable(ctx))
	var err error
	if len(w.replaceErrs) > 0 {
		err, w.replaceErrs = w.replaceErrs[0], w.replaceErrs[1:]
	}
	w.mu.Unlock()
	row, _ := w.instances.FindByProjectID(inst.ProjectID)
	w.statusesSeen = append(w.statusesSeen, row.Status)
	return err
}

func (w *inPlaceWorld) WaitHostFirewall(context.Context) error {
	w.record("wait-firewall")
	return w.firewallWait
}

func (w *inPlaceWorld) Probe(context.Context, string) error {
	w.record("probe")
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.probeErrs) > 0 {
		err := w.probeErrs[0]
		w.probeErrs = w.probeErrs[1:]
		return err
	}
	return nil
}

func (w *inPlaceWorld) ProjectStatusChanged(_, status string) { w.record("observed:" + status) }

func newInPlaceWorld(t *testing.T, project *domain.DatabaseInstance) (*inPlaceWorld, *InPlaceRestore) {
	t.Helper()
	instances, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := instances.Create(project); err != nil {
		t.Fatal(err)
	}
	w := &inPlaceWorld{instances: instances}
	restorer := NewInPlaceRestore(InPlaceRestoreConfig{
		Projects: w, Instances: instances, Probe: w, Observers: []StatusObserver{w},
	})
	return w, restorer
}

func inPlaceProject() *domain.DatabaseInstance {
	return &domain.DatabaseInstance{
		ProjectID: "proj-a", OrgID: "org", Status: string(domain.StatusActive),
		BackupEnabled: boolPtr(true), DeletionProtection: boolPtr(true),
	}
}

func restoreAt() domain.RestoreRequest {
	return domain.RestoreRequest{Mode: domain.RestoreModeInPlace, ConfirmReplace: true, TargetProjectID: "proj-a"}
}

func phasesOf(ctx context.Context) (context.Context, *[]string) {
	phases := []string{}
	var mu sync.Mutex
	return context.WithValue(ctx, restoreProgressKey{}, func(p string) {
		mu.Lock()
		defer mu.Unlock()
		phases = append(phases, p)
	}), &phases
}

func TestInPlaceRestore_ReplacesTheDatabaseAfterASafetyBackup(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	ctx, phases := phasesOf(context.Background())

	if err := restorer.Restore(ctx, w, "proj-a", restoreAt()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	want := []string{"hold", "target", "observed:RESTORING", "stop-writes", "safety-backup", "target:safety-1", "observed:RESTORING",
		"stop-replication",
		"replace", "reapply-credentials", "probe", "restart-replication", "announce", "observed:ACTIVE", "resume-writes"}
	if strings.Join(w.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("calls:\n got %v\nwant %v", w.calls, want)
	}
	if w.statusesSeen[0] != string(domain.StatusRestoring) {
		t.Errorf("the project must not be served while its database is replaced, saw %s", w.statusesSeen[0])
	}
	if w.targets[0]["targetTime"] != "2026-10-07T12:00:00Z" {
		t.Errorf("replaced to %v", w.targets[0])
	}
	row, _ := w.instances.FindByProjectID("proj-a")
	if row.Status != string(domain.StatusActive) || row.FailureReason != "" || row.CurrentStep != "" {
		t.Errorf("after the restore: %+v", row)
	}
	if row.DeletionProtection == nil || !*row.DeletionProtection {
		t.Error("a replace must not drop the project's deletion protection")
	}
	if !w.released {
		t.Error("the project's lease must be released")
	}
	wantPhases := []string{domain.RestoreStepStoppingWrites, domain.RestoreStepSafetyBackup, domain.RestoreStepReplacing, domain.RestoreStepChecking}
	if strings.Join(*phases, ",") != strings.Join(wantPhases, ",") {
		t.Errorf("phases %v, want %v", *phases, wantPhases)
	}
}

func TestInPlaceRestore_AnUnreachableTargetChangesNothing(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.targetErr = ErrRestoreTargetNotArchived

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	if !errors.Is(err, ErrRestoreTargetNotArchived) {
		t.Fatalf("got %v", err)
	}
	if strings.Join(w.calls, ",") != "hold,target" {
		t.Fatalf("nothing may be touched: %v", w.calls)
	}
	if !w.released {
		t.Error("lease not released")
	}
}

func TestInPlaceRestore_AFailedSafetyBackupChangesNothing(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.backupErr = errors.New("backup FAILED")

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	var public *InPlaceRestoreError
	if !errors.As(err, &public) || !strings.Contains(public.Public, "nothing was changed") {
		t.Fatalf("got %v", err)
	}
	for _, call := range w.calls {
		if call == "replace" {
			t.Fatalf("the database must not be touched without a safety backup: %v", w.calls)
		}
	}
	row, _ := w.instances.FindByProjectID("proj-a")
	if row.Status != string(domain.StatusActive) {
		t.Errorf("status %s", row.Status)
	}
}

func TestInPlaceRestore_AFailedReplaceIsRolledBackToTheSafetyBackup(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{errors.New("recovered cluster never became ready")}
	ctx, phases := phasesOf(context.Background())

	err := restorer.Restore(ctx, w, "proj-a", restoreAt())
	var public *InPlaceRestoreError
	if !errors.As(err, &public) || !strings.Contains(public.Public, "back as it was when writes were stopped") || !strings.Contains(public.Public, "safety-1") {
		t.Fatalf("got %v", err)
	}
	if len(w.targets) != 2 || w.targets[1]["backupID"] != "safety-1" {
		t.Fatalf("the rollback recovers the safety backup: %v", w.targets)
	}
	row, _ := w.instances.FindByProjectID("proj-a")
	if row.Status != string(domain.StatusActive) {
		t.Errorf("a rolled-back project is usable again, got %s", row.Status)
	}
	if !hasEntry(*phases, domain.RestoreStepRollingBack) {
		t.Errorf("phases %v", *phases)
	}
}

func TestInPlaceRestore_AFailedProbeIsRolledBack(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.probeErrs = []error{errors.New("connection refused")}

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	if err == nil || len(w.targets) != 2 {
		t.Fatalf("err=%v targets=%v", err, w.targets)
	}
	row, _ := w.instances.FindByProjectID("proj-a")
	if row.Status != string(domain.StatusActive) {
		t.Errorf("status %s", row.Status)
	}
}

func TestInPlaceRestore_AFailedRollbackLeavesTheProjectStoppedWithTheWayBack(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{errors.New("first"), errors.New("second")}

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	var public *InPlaceRestoreError
	if !errors.As(err, &public) || !strings.Contains(public.Public, "safety-1") {
		t.Fatalf("got %v", err)
	}
	row, _ := w.instances.FindByProjectID("proj-a")
	if row.Status != string(domain.StatusRestoring) {
		t.Fatalf("a project with no confirmed database must not be served, got %s", row.Status)
	}
	if row.CurrentStep != domain.RestoreStepRestoreStopped || !strings.Contains(row.FailureReason, "safety-1") {
		t.Errorf("the project must say how to get its data back: %+v", row)
	}
}

func TestInPlaceRestore_RefusesAProjectWithoutBackups(t *testing.T) {
	project := inPlaceProject()
	project.BackupEnabled = boolPtr(false)
	w, restorer := newInPlaceWorld(t, project)

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	if !errors.Is(err, ErrInPlaceNoBackups) {
		t.Fatalf("got %v", err)
	}
}

// A restore that was interrupted left the project RESTORING. Restoring again
// works from the project's backups; there is no running database to back up.
func TestInPlaceRestore_AgainAfterAnInterruptionSkipsTheSafetyBackup(t *testing.T) {
	project := inPlaceProject()
	project.Status = string(domain.StatusRestoring)
	project.CurrentStep = domain.RestoreStepRestoreStopped
	project.FailureReason = "interrupted"
	w, restorer := newInPlaceWorld(t, project)

	// The interrupted run had removed the database: there is nothing to back up.
	if err := restorer.Restore(context.Background(), &identified{inPlaceWorld: w, reads: []identityRead{noneLeft}}, "proj-a", restoreAt()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if hasEntry(w.calls, "safety-backup") {
		t.Errorf("no running database to back up: %v", w.calls)
	}
	row, _ := w.instances.FindByProjectID("proj-a")
	if row.Status != string(domain.StatusActive) || row.FailureReason != "" {
		t.Errorf("after the restore: %+v", row)
	}
}

func TestInPlaceRestore_AgainAfterAnInterruptionThatFailsStaysStopped(t *testing.T) {
	project := inPlaceProject()
	project.Status = string(domain.StatusRestoring)
	project.CurrentStep = domain.RestoreStepRestoreStopped
	w, restorer := newInPlaceWorld(t, project)
	w.replaceErrs = []error{errors.New("boom")}

	// The interrupted run had removed the database: there is nothing to back up.
	if err := restorer.Restore(context.Background(), &identified{inPlaceWorld: w, reads: []identityRead{noneLeft}}, "proj-a", restoreAt()); err == nil {
		t.Fatal("want an error")
	}
	if len(w.targets) != 1 {
		t.Errorf("no safety backup to roll back to: %v", w.targets)
	}
	row, _ := w.instances.FindByProjectID("proj-a")
	if row.Status != string(domain.StatusRestoring) || row.CurrentStep != domain.RestoreStepRestoreStopped {
		t.Errorf("after the failure: %+v", row)
	}
}

func TestInPlaceRestore_ABusyProjectIsRefused(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.holdErr = ErrProjectOperationRunning

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("got %v", err)
	}
}

func hasEntry(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// A failure after the swap is rolled back like a failed swap; a watcher that
// cannot be stopped does not stop the restore.
func TestInPlaceRestore_AFailedCheckAfterTheSwapIsRolledBack(t *testing.T) {
	for _, failing := range []string{"reapply-credentials", "probe"} {
		t.Run(failing, func(t *testing.T) {
			w, restorer := newInPlaceWorld(t, inPlaceProject())
			w.failOnce = map[string]error{failing: errors.New("boom"), "stop-replication": errors.New("not running")}
			if failing == "probe" {
				w.probeErrs = []error{errors.New("boom")}
			}

			err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())
			var public *InPlaceRestoreError
			if !errors.As(err, &public) || !strings.Contains(public.Public, "back as it was when writes were stopped") {
				t.Fatalf("got %v", err)
			}
			if len(w.targets) != 2 {
				t.Errorf("targets %v", w.targets)
			}
		})
	}
}

// A purge that fails after the passwords are set back leaves the preview logins locked; the restore still finishes.
func TestInPlaceRestore_AFailedPreviewLoginPurgeDoesNotRollTheRestoreBack(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.failOnce = map[string]error{"reapply-credentials": fmt.Errorf("%w: boom", ErrPreviewLoginPurge)}
	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	want := []string{"replace", "reapply-credentials", "probe", "restart-replication", "announce", "observed:ACTIVE", "resume-writes"}
	if got := strings.Join(w.calls, ","); !strings.HasSuffix(got, strings.Join(want, ",")) {
		t.Fatalf("calls: %v, want them to end with %v", w.calls, want)
	}
}

// EXC-1213, EXC-1219: a rollback says how far the database is back, and which
// safety backup was taken.
func TestInPlaceRestore_ARollbackSaysWhichCopyTheDatabaseIsBackTo(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{errors.New("recovered cluster never became ready")}
	began := time.Now().UTC().Truncate(time.Second)

	var public *InPlaceRestoreError
	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); !errors.As(err, &public) {
		t.Fatalf("got %v", err)
	}
	said := regexp.MustCompile(`^the restore did not complete\. The database is back as it was when writes were stopped for the restore, at (\S+) \(safety backup safety-1\)\. Rows saved while the restored database was being checked are in backup safety-1$`).FindStringSubmatch(public.Public)
	if said == nil {
		t.Fatalf("says %q", public.Public)
	}
	if at, err := time.Parse(time.RFC3339, said[1]); err != nil || at.Before(began) || at.After(time.Now()) {
		t.Errorf("stop time %q (%v)", said[1], err)
	}
}

// EXC-1284: a transaction id or a restore point name the backup used does not hold is learned only from the
// recovery, so the answer says it, and that the database is back.
func TestInPlaceRestore_ARecoveryThatNeverFoundThePointSaysSo(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	// As a single host answers it: the recovery stopped, and the database that never opened cannot be closed or
	// copied any more.
	w.replaceErrs = []error{fmt.Errorf("%w: %w", ErrNeverOpened, ErrRestoreTargetNotReached)}
	stops := 0
	w.onStop = func(context.Context) {
		if stops++; stops > 1 {
			w.stopErr = errors.New("exit code 137")
		}
	}

	var public *InPlaceRestoreError
	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); !errors.As(err, &public) {
		t.Fatalf("got %v", err)
	}
	said := regexp.MustCompile(`^the restore did not complete\. The database is back as it was when writes were stopped for the restore, ` +
		`at \S+ \(safety backup safety-1\)\. The point you asked for was not found in the backup that was used$`)
	if !said.MatchString(public.Public) {
		t.Fatalf("says %q", public.Public)
	}
}

// A replay that was given up leaves the database put back, and says what works instead.
func TestInPlaceRestore_AStalledReplaySaysWhatWorks(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{fmt.Errorf("replay: %w", ErrReplayStalled)}

	var public *InPlaceRestoreError
	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); !errors.As(err, &public) {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(public.Public, "back as it was") || !strings.Contains(public.Public, "the time of a backup needs no replay") {
		t.Fatalf("says %q", public.Public)
	}
}

// Without that proof a database that can no longer be closed is kept: it is neither copied nor replaced (EXC-1228).
func TestInPlaceRestore_ADatabaseNotProvenUnopenedIsKept(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{fmt.Errorf("%w: the restored database stopped during recovery", ErrRestoreTargetNotReached)}
	stops := 0
	w.onStop = func(context.Context) {
		if stops++; stops > 1 {
			w.stopErr = errors.New("exit code 137")
		}
	}

	var public *InPlaceRestoreError
	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); !errors.As(err, &public) {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(public.Public, "could not be copied, so it was kept") || len(w.targets) != 1 {
		t.Errorf("says %q after replacing %d times", public.Public, len(w.targets))
	}
}
