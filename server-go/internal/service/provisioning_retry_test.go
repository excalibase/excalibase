package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-762: a project whose database failed to build and was rolled back builds
// it again under its own id and namespace.

const retryActor = "user-1"

type retryFixture struct {
	svc       *ProvisioningService
	store     *storage.FileSystemStore
	mock      *k8s.MockClient
	ledger    *fakestore.RetryLedger
	deleter   *fakeObjectDeleter
	projectID string
	namespace string
	now       time.Time
}

// newRetryFixture provisions a project whose build fails after its namespace
// was made, so the row is FAILED with a rollback that deleted the namespace.
func newRetryFixture(t *testing.T) *retryFixture {
	t.Helper()
	svc, store, mock := setupProvisioningTest(t)
	f := &retryFixture{svc: svc, store: store, mock: mock, ledger: fakestore.NewRetryLedger(),
		deleter: newFakeObjectDeleter(), now: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	svc.SetFailedRetry(f.ledger, f.ledger)
	svc.SetRetryClock(func() time.Time { return f.now })
	svc.SetBackupPurger(newTestPurger(f.deleter))
	svc.SetBackupCredentials(newTestIssuer(t, &recordingMinter{}, f.deleter))

	mock.CRDError = errors.New("cluster rejected")
	resp, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "retry-db", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17",
	})
	mock.CRDError = nil
	if err != nil || resp.Status != rowFailed {
		t.Fatalf("setup: the create should have failed: %+v %v", resp, err)
	}
	f.projectID, f.namespace = resp.ProjectID, "org1-"+resp.ProjectID
	if mock.Namespaces[f.namespace] {
		t.Fatal("setup: the failed create left its namespace")
	}
	mock.Calls = nil
	return f
}

func (f *retryFixture) retry() (*domain.ProvisioningResponse, error) {
	return f.svc.RetryFailedProject(context.Background(), f.projectID, retryActor, "")
}

func (f *retryFixture) row(t *testing.T) *domain.DatabaseInstance {
	t.Helper()
	row, err := f.store.FindByProjectID(f.projectID)
	if err != nil || row == nil {
		t.Fatalf("read project: %v", err)
	}
	return row
}

// change edits the stored row, to stage a case the pipeline does not produce on demand.
func (f *retryFixture) change(t *testing.T, edit func(*domain.DatabaseInstance)) {
	t.Helper()
	row := f.row(t)
	edit(row)
	if err := f.store.Update(row); err != nil {
		t.Fatal(err)
	}
}

func (f *retryFixture) attempts(t *testing.T) int {
	t.Helper()
	got, err := f.ledger.RetryAttemptsSince(context.Background(), f.projectID, f.now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return len(got)
}

func (f *retryFixture) auditActions(t *testing.T) []string {
	t.Helper()
	entries, _ := f.ledger.ProjectAudit(context.Background(), f.projectID)
	actions := make([]string, 0, len(entries))
	for _, entry := range entries {
		actions = append(actions, entry.Action+":"+entry.Outcome)
	}
	return actions
}

func (f *retryFixture) namespaceDeletes() int {
	n := 0
	for _, call := range f.mock.Calls {
		if strings.HasPrefix(call, "DeleteNamespace:") {
			n++
		}
	}
	return n
}

func TestARolledBackFailedProjectBuildsItsDatabaseAgain(t *testing.T) {
	f := newRetryFixture(t)

	resp, err := f.retry()
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if resp.Status != rowActive || resp.NoDatabase || resp.Host == "" {
		t.Fatalf("response %+v, want ACTIVE with a database", resp)
	}
	row := f.row(t)
	if row.ProjectID != f.projectID || row.Namespace != f.namespace || row.NoDatabase || row.Status != rowActive ||
		row.FailureReason != "" || row.RollbackLog != "" {
		t.Fatalf("row %+v, want the same project and namespace, built, with the failure cleared", row)
	}
	if _, ok := f.mock.CRDs[f.namespace+"/"+f.projectID+"-postgres"]; !ok {
		t.Fatal("no cluster in the project's namespace")
	}
	if namespaceCreations(f.mock) != 1 || f.mock.NamespaceLabels[f.namespace] == nil {
		t.Fatalf("namespace created %d times, labels %v; want once, labelled for the org", namespaceCreations(f.mock), f.mock.NamespaceLabels[f.namespace])
	}
	if f.attempts(t) != 1 {
		t.Fatalf("%d attempts recorded, want 1", f.attempts(t))
	}
	if got, want := f.auditActions(t), []string{"retry_requested:", "retry_finished:active"}; !slices.Equal(got, want) {
		t.Fatalf("audit %v, want %v", got, want)
	}
}

func TestOnlyAFailedProjectIsRetried(t *testing.T) {
	f := newRetryFixture(t)
	f.change(t, func(row *domain.DatabaseInstance) { row.Status, row.CurrentStage = rowActive, domain.StageCompleted })

	if _, err := f.retry(); !errors.Is(err, ErrProjectNotFailed) {
		t.Fatalf("got %v, want ErrProjectNotFailed", err)
	}
	assertNothingStarted(t, f)
}

// assertNothingStarted pins that a refusal changed nothing: no namespace, no
// attempt, no audit.
func assertNothingStarted(t *testing.T, f *retryFixture) {
	t.Helper()
	if namespaceCreations(f.mock) != 0 || f.namespaceDeletes() != 0 {
		t.Fatalf("a refused retry touched the cluster: %v", f.mock.Calls)
	}
	if f.attempts(t) != 0 {
		t.Fatalf("a refused retry was counted: %d", f.attempts(t))
	}
}

func TestARollbackThatIsNotProvenCompleteIsNotRetried(t *testing.T) {
	// The one the sweep will finish is answered as still cleaning up; the rest cannot be retried.
	want := map[string]error{"a cleanup failed": ErrRetryCleanupPending}
	cases := map[string]func(*domain.DatabaseInstance){
		"a cleanup failed": func(row *domain.DatabaseInstance) {
			row.RollbackLog = rollbackLogOf(row, provisioner.CleanupResult{Name: deleteNamespaceCleanup(row.Namespace), OK: false, Error: "forbidden", ForFailure: row.FailureReason})
		},
		"the log is empty":    func(row *domain.DatabaseInstance) { row.RollbackLog = "" },
		"the log is not json": func(row *domain.DatabaseInstance) { row.RollbackLog = "{not json" },
		"the log is for an older failure": func(row *domain.DatabaseInstance) {
			row.RollbackLog = rollbackLogOf(row, provisioner.CleanupResult{Name: deleteNamespaceCleanup(row.Namespace), OK: true, ForFailure: "an earlier failure"})
		},
		"the namespace was never deleted": func(row *domain.DatabaseInstance) {
			row.RollbackLog = rollbackLogOf(row, provisioner.CleanupResult{Name: "delete vault entry", OK: true, ForFailure: row.FailureReason})
		},
		"the namespace is not the project's own": func(row *domain.DatabaseInstance) { row.Namespace = "someone-elses" },
		"the project is protected": func(row *domain.DatabaseInstance) {
			on := true
			row.DeletionProtection = &on
		},
		"it is a failed restore": func(row *domain.DatabaseInstance) {
			row.RestoredFromProjectID, row.FailureReason = "src", failedRestoreReason
		},
		"it is a failed major upgrade": func(row *domain.DatabaseInstance) {
			row.RollbackLog = ""
			row.FailureReason = "the upgrade stopped before it finished. Its data from just before the upgrade is in backup b-1"
		},
	}
	for name, stage := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRetryFixture(t)
			f.change(t, stage)
			expected := want[name]
			if expected == nil {
				expected = ErrRetryNotRecoverable
			}
			if _, err := f.retry(); !errors.Is(err, expected) {
				t.Fatalf("got %v, want %v", err, expected)
			}
			assertNothingStarted(t, f)
			if f.row(t).Status != rowFailed {
				t.Fatal("a refused retry moved the project")
			}
		})
	}
}

func rollbackLogOf(row *domain.DatabaseInstance, results ...provisioner.CleanupResult) string {
	encoded, err := json.Marshal(results)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func TestAnAdmissionRefusalChangesNothing(t *testing.T) {
	cases := map[string]struct {
		stage func(*domain.DatabaseInstance)
		want  error
	}{
		"an engine version the platform does not run": {func(row *domain.DatabaseInstance) { row.PostgresVersion = "9" }, ErrDatabaseRequestInvalid},
		"DocumentDB where it is not installed":        {func(row *domain.DatabaseInstance) { row.DocumentDB = true }, ErrDocumentDBNotInstalled},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRetryFixture(t)
			f.change(t, c.stage)
			if _, err := f.retry(); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
			assertNothingStarted(t, f)
			if f.row(t).Status != rowFailed {
				t.Fatal("a refused retry moved the project")
			}
		})
	}
}

// Without the capability to add a database to a project the store cannot do it.
type storeWithoutDatabaseAdds struct{ storage.InstanceStore }

func TestAStoreThatCannotAddADatabaseRefusesTheRetryBeforeAnythingChanges(t *testing.T) {
	f := newRetryFixture(t)
	f.svc.store = storeWithoutDatabaseAdds{f.store}
	if _, err := f.retry(); err == nil {
		t.Fatal("the retry was admitted by a store that cannot add a database")
	}
	assertNothingStarted(t, f)
}

func TestAProjectOfAnotherDeploymentModeIsNotRetriedHere(t *testing.T) {
	f := newRetryFixture(t)
	f.change(t, func(row *domain.DatabaseInstance) { row.DeploymentMode = domain.ModeDocker })
	if _, err := f.retry(); !errors.Is(err, ErrRetryWrongMode) {
		t.Fatalf("got %v, want ErrRetryWrongMode", err)
	}
	assertNothingStarted(t, f)
}

func TestARetryNeedsItsStores(t *testing.T) {
	f := newRetryFixture(t)
	f.svc.SetFailedRetry(nil, nil)
	if _, err := f.retry(); !errors.Is(err, ErrRetryUnavailable) {
		t.Fatalf("got %v, want ErrRetryUnavailable", err)
	}
	assertNothingStarted(t, f)
}

func TestAnUnknownProjectIsNotRetried(t *testing.T) {
	f := newRetryFixture(t)
	if _, err := f.svc.RetryFailedProject(context.Background(), "no-such-project", retryActor, ""); err == nil {
		t.Fatal("a project that does not exist was retried")
	}
}

// A project that failed to be created without a database has none to build.
func TestAFailedProjectThatNeverHadADatabaseIsNotRetried(t *testing.T) {
	f := newRetryFixture(t)
	row := f.row(t)
	row.ProjectID, row.NoDatabase = "proj-nodb", true
	row.Namespace = "org1-proj-nodb"
	row.RollbackLog = rollbackLogOf(row, provisioner.CleanupResult{Name: deleteNamespaceCleanup(row.Namespace), OK: true, ForFailure: row.FailureReason})
	if err := f.store.Create(row); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RetryFailedProject(context.Background(), "proj-nodb", retryActor, ""); !errors.Is(err, ErrRetryNotRecoverable) {
		t.Fatalf("got %v, want ErrRetryNotRecoverable", err)
	}
	assertNothingStarted(t, f)
}
