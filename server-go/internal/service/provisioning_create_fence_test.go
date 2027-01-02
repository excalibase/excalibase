package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1048: a create whose lease was lost can still be running. The recovery marks the row FAILED, with its
// removal pending, before it removes anything, so that create can no longer make the project ACTIVE.

// The create is alive and finishes while the recovery is about to remove its cluster.
func TestRecoverInterruptedCreate_CreateFinishingBetweenFenceAndRemovalNeverEndsActive(t *testing.T) {
	f := newCreateFixture(t)
	other := f.otherPod()
	accepted, err := f.svc.ProvisionInBackground(context.Background(), postgresCreate())
	if err != nil {
		t.Fatal(err)
	}
	f.claims.die(accepted.ProjectID)
	cluster := &hookedCluster{MockClient: f.mock}
	cluster.onDelete = func() {
		cluster.onDelete = nil
		f.builds[0]()
	}
	other.k8sClient = cluster

	if got := other.RecoverInterruptedCreates(context.Background()); !slices.Equal(got, []string{accepted.ProjectID}) {
		t.Fatalf("recovered %v", got)
	}

	got := f.row(t, accepted.ProjectID)
	if got.Status != "FAILED" || got.FailureReason != CreateInterruptedReason {
		t.Fatalf("row %s %q: a project whose parts are removed must end FAILED", got.Status, got.FailureReason)
	}
	if f.mock.Namespaces[got.Namespace] {
		t.Fatal("the namespace was left")
	}
	if !rollbackProven(got, deleteNamespaceCleanup(got.Namespace)) {
		t.Fatalf("rollback log %q does not prove the removal", got.RollbackLog)
	}
}

// finishingFirst makes the project ACTIVE just before the recovery's first conditional write.
type finishingFirst struct {
	*storage.FileSystemStore
	done bool
}

func (s *finishingFirst) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if !s.done {
		s.done = true
		row, err := s.FileSystemStore.FindByProjectID(inst.ProjectID)
		if err != nil {
			return err
		}
		finished := row.Clone()
		finished.Status, finished.CurrentStage = string(domain.StatusActive), domain.StageCompleted
		if err := s.FileSystemStore.Update(finished); err != nil {
			return err
		}
	}
	return s.FileSystemStore.UpdateIfStatus(inst, expected)
}

func TestRecoverInterruptedCreate_ACreateThatFinishedFirstKeepsEverything(t *testing.T) {
	f := newCreateFixture(t)
	row := f.startCut(t, postgresCreate())
	f.dieAt(t, row, domain.StageRoleCreation, true, true)
	logins := len(f.svc.vault.(*fakeVault).all())
	f.svc.store = &finishingFirst{FileSystemStore: f.store}

	if got := f.svc.RecoverInterruptedCreates(context.Background()); len(got) != 0 {
		t.Fatalf("recovered %v", got)
	}
	if got := f.row(t, row.ProjectID); got.Status != "ACTIVE" {
		t.Fatalf("status %s", got.Status)
	}
	if !f.mock.Namespaces[row.Namespace] || len(f.svc.vault.(*fakeVault).all()) != logins {
		t.Fatal("something of a finished project was removed")
	}
}

// failingDoneWrite refuses the write that records the removal as done.
type failingDoneWrite struct {
	*storage.FileSystemStore
	failures int
}

func (s *failingDoneWrite) RecordRollbackRetry(projectID, rollbackLog, reason, expected string) error {
	if s.failures > 0 {
		s.failures--
		return errors.New("platform database unreachable")
	}
	return s.FileSystemStore.RecordRollbackRetry(projectID, rollbackLog, reason, expected)
}

func TestRecoverInterruptedCreate_PassCutAfterFenceIsFinishedByNextPass(t *testing.T) {
	cuts := map[string]func(*createFixture) (mend func()){
		"the cluster could not be removed": func(f *createFixture) func() {
			f.mock.DeleteNamespaceError = errors.New("api server gone")
			return func() { f.mock.DeleteNamespaceError = nil }
		},
		"the removal could not be recorded": func(f *createFixture) func() {
			f.svc.store = &failingDoneWrite{FileSystemStore: f.store, failures: 1}
			return func() {}
		},
	}
	for name, cut := range cuts {
		t.Run(name, func(t *testing.T) { requireCutThenFinished(t, cut) })
	}
}

// requireCutThenFinished cuts one pass after its fence, then lets the next one finish.
func requireCutThenFinished(t *testing.T, cut func(*createFixture) (mend func())) {
	t.Helper()
	f := newCreateFixture(t)
	row := f.startCut(t, postgresCreate())
	f.dieAt(t, row, domain.StageWaitingForReady, true, true)
	mend := cut(f)

	if got := f.svc.RecoverInterruptedCreates(context.Background()); len(got) != 0 {
		t.Fatalf("reported settled: %v", got)
	}
	got := f.row(t, row.ProjectID)
	if got.Status != "FAILED" || got.FailureReason != CreateInterruptedReason || got.FailureStage != domain.StageWaitingForReady {
		t.Fatalf("row %s %q at %q: fenced first, with where it stopped", got.Status, got.FailureReason, got.FailureStage)
	}
	if rollbackProven(got, deleteNamespaceCleanup(got.Namespace)) {
		t.Fatalf("rollback log %q proves a removal that was not recorded", got.RollbackLog)
	}
	if f.claims.held(row.ProjectID) {
		t.Fatal("the stopped pass kept the lease")
	}
	// The cleanup sweep does not take the row for one of its own.
	if done := f.svc.RetryFailedRollbacks(context.Background()); len(done) != 0 {
		t.Fatalf("the rollback sweep settled %v", done)
	}

	mend()
	if got := f.svc.RecoverInterruptedCreates(context.Background()); !slices.Equal(got, []string{row.ProjectID}) {
		t.Fatalf("next pass recovered %v", got)
	}
	f.requireSettled(t, row, domain.StageWaitingForReady)
	if again := f.svc.RecoverInterruptedCreates(context.Background()); len(again) != 0 {
		t.Fatalf("a settled project was recovered again: %v", again)
	}
}

func TestRetryOfFailedCreate_WaitsForPendingRemoval(t *testing.T) {
	f := newCreateFixture(t)
	ledger := fakestore.NewRetryLedger()
	f.svc.SetFailedRetry(ledger, ledger)
	f.svc.SetBackupPurger(newTestPurger(newFakeObjectDeleter()))
	row := f.startCut(t, postgresCreate())
	f.dieAt(t, row, domain.StageWaitingForReady, true, false)
	f.mock.DeleteNamespaceError = errors.New("api server gone")
	f.svc.RecoverInterruptedCreates(context.Background())

	_, err := f.svc.RetryFailedProject(context.Background(), row.ProjectID, retryActor, "")
	if !errors.Is(err, ErrRetryCleanupPending) {
		t.Fatalf("retry with the removal pending answered %v, want cleanup pending", err)
	}
	if got := f.row(t, row.ProjectID); got.Status != "FAILED" {
		t.Fatalf("status %s", got.Status)
	}

	f.mock.DeleteNamespaceError = nil
	f.svc.RecoverInterruptedCreates(context.Background())
	f.svc.SetBackgroundRunner(func(run func()) { run() })
	resp, err := f.svc.RetryFailedProject(context.Background(), row.ProjectID, retryActor, "")
	if err != nil || resp.Status != "ACTIVE" {
		t.Fatalf("retry after the removal: %+v %v", resp, err)
	}
}

// settledSinceListing answers the listing a pass read before another writer settled the row.
type settledSinceListing struct {
	*storage.FileSystemStore
	listed []*domain.DatabaseInstance
}

func (s *settledSinceListing) FindAll() ([]*domain.DatabaseInstance, error) { return s.listed, nil }

// The recovery now admits a FAILED row, so one that failed on its own since the listing must be left as it is.
func TestRecoverInterruptedCreate_ARowFailedSinceTheListingIsLeftAlone(t *testing.T) {
	f := newCreateFixture(t)
	row := f.startCut(t, postgresCreate())
	f.dieAt(t, row, domain.StageWaitingForReady, true, false)
	stale := &settledSinceListing{FileSystemStore: f.store, listed: []*domain.DatabaseInstance{f.row(t, row.ProjectID)}}
	failed := f.row(t, row.ProjectID)
	failed.Status, failed.CurrentStage = string(domain.StageFailed), domain.StageFailed
	failed.FailureReason = "the build's own failure"
	if err := f.store.Update(failed); err != nil {
		t.Fatal(err)
	}
	f.svc.store = stale

	if got := f.svc.RecoverInterruptedCreates(context.Background()); len(got) != 0 {
		t.Fatalf("recovered %v", got)
	}
	if got := f.row(t, row.ProjectID); got.FailureReason != "the build's own failure" || got.RollbackLog != "" {
		t.Fatalf("the row was written over: %q %q", got.FailureReason, got.RollbackLog)
	}
	if !f.mock.Namespaces[row.Namespace] {
		t.Fatal("something of a row the recovery does not own was removed")
	}
}
