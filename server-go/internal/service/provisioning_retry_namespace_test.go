package service

import (
	"context"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// EXC-762: the old namespace may still be terminating, and one that exists is
// never adopted: it would carry no binding, fence or quota of ours.

func TestAnExistingNamespaceIsNeverAdopted(t *testing.T) {
	f := newRetryFixture(t)
	f.mock.Namespaces[f.namespace] = true

	_, err := f.retry()
	if !errors.Is(err, ErrRetryCleanupPending) {
		t.Fatalf("got %v, want ErrRetryCleanupPending", err)
	}
	if namespaceCreations(f.mock) != 0 || f.namespaceDeletes() != 0 {
		t.Fatalf("the retry touched a namespace it does not own: %v", f.mock.Calls)
	}
	if f.row(t).Status != rowFailed {
		t.Fatal("a refused retry moved the project")
	}
	// A refusal for cleanup still finishing is neither an attempt nor audited.
	if f.attempts(t) != 0 {
		t.Fatalf("a refusal for cleanup still finishing counted as %d attempts", f.attempts(t))
	}
	if got := f.auditActions(t); len(got) != 0 {
		t.Fatalf("audit %v, want nothing", got)
	}
}

func TestARetryWaitsOutATerminatingNamespaceAndThenBuilds(t *testing.T) {
	f := newRetryFixture(t)
	f.mock.Namespaces[f.namespace] = true // still terminating
	if _, err := f.retry(); !errors.Is(err, ErrRetryCleanupPending) {
		t.Fatalf("while terminating: %v", err)
	}
	delete(f.mock.Namespaces, f.namespace) // gone

	resp, err := f.retry()
	if err != nil || resp.Status != rowActive {
		t.Fatalf("once the namespace is gone: %+v %v", resp, err)
	}
	if f.attempts(t) != 1 {
		t.Fatalf("%d attempts, want only the one that was past the namespace", f.attempts(t))
	}
}

// A namespace stuck terminating refuses forever: repeating the request must not
// grow the audit table or purge the backups of a cluster that may still archive.
func TestARepeatedRefusalForATerminatingNamespaceWritesNoAuditAndPurgesNothing(t *testing.T) {
	f := newRetryFixture(t)
	f.mock.Namespaces[f.namespace] = true
	f.deleter.keys = append(f.deleter.keys, f.projectID+"/cloud/wals/1")

	for range 3 {
		if _, err := f.retry(); !errors.Is(err, ErrRetryCleanupPending) {
			t.Fatalf("got %v, want ErrRetryCleanupPending", err)
		}
	}
	if got := f.auditActions(t); len(got) != 0 {
		t.Fatalf("audit %v, want nothing", got)
	}
	if len(f.deleter.remaining()) != 1 {
		t.Fatalf("backups were purged under a namespace that still exists: %v", f.deleter.remaining())
	}
}

func TestANamespaceThatAppearsBetweenTheCheckAndTheCreateIsNotAdoptedOrDeleted(t *testing.T) {
	f := newRetryFixture(t)
	f.mock.NamespaceError = apierrors.NewAlreadyExists(schema.GroupResource{Resource: "namespaces"}, f.namespace)

	if _, err := f.retry(); !errors.Is(err, ErrRetryCleanupPending) {
		t.Fatalf("got %v, want ErrRetryCleanupPending", err)
	}
	if f.namespaceDeletes() != 0 {
		t.Fatalf("a namespace that is not ours was deleted: %v", f.mock.Calls)
	}
	row := f.row(t)
	if row.Status != rowFailed || row.FailureReason == "" {
		t.Fatalf("row %+v, want FAILED as before", row)
	}
	if f.attempts(t) != 0 {
		t.Fatalf("an attempt that never got a namespace counted: %d", f.attempts(t))
	}
}

// A create that failed part-way (the namespace made, its fence or quota not)
// leaves a namespace that is ours, and it is removed.
func TestAHalfMadeNamespaceIsRemovedAgain(t *testing.T) {
	f := newRetryFixture(t)
	f.mock.NamespaceError = errors.New("quota could not be created")

	if _, err := f.retry(); err == nil {
		t.Fatal("the retry succeeded without a namespace")
	}
	if f.namespaceDeletes() != 1 {
		t.Fatalf("namespace deletes %d, want the half-made one removed", f.namespaceDeletes())
	}
	if f.row(t).Status != rowFailed {
		t.Fatal("the project did not stay FAILED")
	}
}

// Each step after the namespace exists undoes it when it fails: the project
// is FAILED as before and no namespace is left unrecorded.
func TestEveryStepAfterTheNamespaceExistsUndoesItWhenItFails(t *testing.T) {
	steps := map[string]func(*retryFixture){
		"the plan of the organisation cannot be read": func(f *retryFixture) { f.svc.SetOrgStore(emptyOrgs()) },
		"the failed attempt's backups cannot be cleared": func(f *retryFixture) {
			f.deleter.listErr = errors.New("object store down")
		},
		"the new database is not admitted": func(f *retryFixture) { f.refuseTheBuild() },
	}
	for name, stage := range steps {
		t.Run(name, func(t *testing.T) {
			f := newRetryFixture(t)
			stage(f)

			if _, err := f.retry(); err == nil {
				t.Fatal("the retry reported success")
			}
			if f.mock.Namespaces[f.namespace] {
				t.Fatal("the namespace the retry made was left behind")
			}
			row := f.row(t)
			if row.Status != rowFailed || row.CurrentStage != domain.StageFailed || row.NoDatabase || row.FailureReason == "" {
				t.Fatalf("row %+v, want FAILED with its failure as before", row)
			}
			if !rollbackProven(row, deleteNamespaceCleanup(row.Namespace)) {
				t.Fatalf("the row's rollback is no longer proven complete: %s", row.RollbackLog)
			}
		})
	}
}

// A namespace delete that cannot be sent is recorded as a failed cleanup, so
// the sweep that finishes rollbacks takes it, and no retry runs before then.
func TestANamespaceThatCannotBeRemovedAgainIsLeftToTheSweep(t *testing.T) {
	f := newRetryFixture(t)
	f.refuseTheBuild()
	f.mock.DeleteNamespaceError = errors.New("api server unavailable")

	if _, err := f.retry(); err == nil {
		t.Fatal("the retry reported success")
	}
	row := f.row(t)
	if row.Status != rowFailed {
		t.Fatalf("row %+v, want FAILED", row)
	}
	results, err := provisioner.ParseCleanupResults(row.RollbackLog)
	if err != nil || !slicesContainsFailedCleanup(results, deleteNamespaceCleanup(f.namespace)) {
		t.Fatalf("rollback log %s, want the namespace delete recorded as failed", row.RollbackLog)
	}
	if f.svc.leftoverOf(row) != leftoverNamespace {
		t.Fatal("the sweep would not finish the namespace delete")
	}
	if _, err := f.retry(); !errors.Is(err, ErrRetryCleanupPending) {
		t.Fatalf("a retry before the sweep finished: got %v, want ErrRetryCleanupPending", err)
	}

	f.mock.DeleteNamespaceError = nil
	if finished := f.svc.RetryFailedRollbacks(t.Context()); len(finished) != 1 {
		t.Fatalf("the sweep finished %v", finished)
	}
	f.allowTheBuild()
	f.now = f.now.Add(RetryCooldown + time.Second)
	if resp, err := f.retry(); err != nil || resp.Status != rowActive {
		t.Fatalf("after the sweep: %+v %v", resp, err)
	}
}

func slicesContainsFailedCleanup(results []provisioner.CleanupResult, name string) bool {
	for _, result := range results {
		if result.Name == name && !result.OK {
			return true
		}
	}
	return false
}

// snapshotsRowOnCreate reads the row the moment the namespace exists, which
// is what a process that died right there would leave behind.
type snapshotsRowOnCreate struct {
	*k8s.MockClient
	f        *retryFixture
	t        *testing.T
	snapshot *domain.DatabaseInstance
}

func (c *snapshotsRowOnCreate) CreateProjectNamespace(ctx context.Context, name, orgID string) error {
	if err := c.MockClient.CreateProjectNamespace(ctx, name, orgID); err != nil {
		return err
	}
	c.snapshot = c.f.row(c.t)
	return nil
}

func TestACreatedNamespaceIsRecordedForTheSweepBeforeAnythingElseRuns(t *testing.T) {
	f := newRetryFixture(t)
	spy := &snapshotsRowOnCreate{MockClient: f.mock, f: f, t: t}
	f.svc.k8sClient = spy

	if _, err := f.retry(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if spy.snapshot == nil {
		t.Fatal("the namespace was never created")
	}
	if f.svc.leftoverOf(spy.snapshot) != leftoverNamespace || rollbackProven(spy.snapshot, deleteNamespaceCleanup(spy.snapshot.Namespace)) {
		t.Fatalf("a restart now would leak the namespace: log %s", spy.snapshot.RollbackLog)
	}
}

func TestAMissingProjectOrNonK8sRowIsNotRetried(t *testing.T) {
	f := newRetryFixture(t)
	f.change(t, func(row *domain.DatabaseInstance) { row.DeploymentMode = "" })
	if _, err := f.retry(); !errors.Is(err, ErrRetryWrongMode) {
		t.Fatalf("empty deployment mode: got %v", err)
	}
	f.change(t, func(row *domain.DatabaseInstance) {
		row.DeploymentMode = domain.ModeK8s
		row.RestoredFromProjectID = "src"
	})
	if _, err := f.retry(); !errors.Is(err, ErrRetryNotRecoverable) {
		t.Fatalf("restored row: got %v", err)
	}
}

// The button shows on a failed project while the sweep still has its namespace to remove: the refusal says
// to come back, and after the sweep's pass the retry is accepted.
func TestARetryWaitsForTheSweepToFinishTheFailedCleanup(t *testing.T) {
	f := newRetryFixture(t)
	left := func(t *testing.T, names ...string) {
		f.change(t, func(row *domain.DatabaseInstance) {
			results := []provisioner.CleanupResult{}
			for _, name := range names {
				results = append(results, provisioner.CleanupResult{Name: name, ForFailure: row.FailureReason, Error: "timed out"})
			}
			encoded, err := provisioner.EncodeCleanupResults(results)
			if err != nil {
				t.Fatal(err)
			}
			row.RollbackLog = encoded
		})
	}
	// A second step nobody retries: waiting would not help, so the answer must not say it would.
	left(t, deleteNamespaceCleanup(f.namespace), "delete something else")
	if _, err := f.retry(); !errors.Is(err, ErrRetryNotRecoverable) {
		t.Fatalf("with a step the sweep does not retry: %v", err)
	}
	left(t, deleteNamespaceCleanup(f.namespace))
	f.mock.Namespaces[f.namespace] = true
	if _, err := f.retry(); !errors.Is(err, ErrRetryCleanupPending) {
		t.Fatalf("before the sweep: %v", err)
	}
	if got := f.svc.RetryFailedRollbacks(context.Background()); len(got) != 1 || got[0] != f.projectID {
		t.Fatalf("the sweep finished %v", got)
	}
	resp, err := f.retry()
	if err != nil || resp.Status != rowActive {
		t.Fatalf("after the sweep: %+v %v", resp, err)
	}
}
