package service

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-762: a failed single-host project is built again under its own id; the
// failed build's removal is its whole cleanup.

// hostProvisioner stands in for the container provisioner: it fails while told
// to and records the removals the rollback and a build ask for.
type hostProvisioner struct {
	mu       sync.Mutex
	failWith error
	built    int
	removed  []string
	removeIs error
}

func (h *hostProvisioner) Provision(_ context.Context, _ domain.ProvisioningRequest, _ config.TierConfig, _ provisioner.StageCallback) (*provisioner.ProvisioningResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failWith != nil {
		return nil, h.failWith
	}
	h.built++
	return &provisioner.ProvisioningResult{Host: "host-db", Port: 5433, DatabaseName: "app", Username: "app", Password: "pw", Namespace: "container-1"}, nil
}

func (h *hostProvisioner) Deprovision(_ context.Context, _, projectID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.removed = append(h.removed, projectID)
	return h.removeIs
}

func (h *hostProvisioner) GetStatus(context.Context, string, string) (*provisioner.ProvisioningStatus, error) {
	return &provisioner.ProvisioningStatus{Ready: true}, nil
}
func (h *hostProvisioner) ConfigureBackup(context.Context, string, string, string, int) error {
	return nil
}
func (h *hostProvisioner) SupportedType() domain.DatabaseType { return domain.PostgreSQL }

func newHostRetryFixture(t *testing.T, rollbackErr error) (*retryFixture, *hostProvisioner) {
	t.Helper()
	svc, store, mock := setupProvisioningTest(t)
	host := &hostProvisioner{failWith: errors.New("container did not become healthy"), removeIs: rollbackErr}
	svc.factory = provisioner.NewFactory(host)
	svc.SetDefaultDeploymentMode(domain.ModeDocker)
	f := &retryFixture{svc: svc, store: store, mock: mock, ledger: fakestore.NewRetryLedger(),
		deleter: newFakeObjectDeleter(), now: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	svc.SetFailedRetry(f.ledger, f.ledger)
	svc.SetRetryClock(func() time.Time { return f.now })
	svc.SetBackupPurger(newTestPurger(f.deleter))
	svc.SetBackupSchedules(newRecordingSchedules())

	resp, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "host-db", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17",
	})
	if err != nil || resp.Status != rowFailed {
		t.Fatalf("setup: the create should have failed: %+v %v", resp, err)
	}
	f.projectID = resp.ProjectID
	host.removed = nil
	return f, host
}

func TestAFailedSingleHostProjectIsBuiltAgainUnderItsOwnID(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil

	resp, err := f.retry()
	if err != nil || resp.Status != rowActive || resp.NoDatabase {
		t.Fatalf("retry: %+v %v, want the project built", resp, err)
	}
	row := f.row(t)
	if row.ProjectID != f.projectID || row.FailureReason != "" || row.RollbackLog != "" || row.NoDatabase || host.built != 1 {
		t.Fatalf("row %+v built %d, want the same project, built once, failure cleared", row, host.built)
	}
	if f.attempts(t) != 1 {
		t.Fatalf("%d attempts, want 1", f.attempts(t))
	}
	if got := f.auditActions(t); len(got) != 2 {
		t.Fatalf("audit %v, want the request and its end", got)
	}
}

func TestASingleHostRetryThatFailsAgainEndsFailedWithItsRollbackProven(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)

	if _, err := f.retry(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	row := f.row(t)
	if row.Status != rowFailed || row.FailureReason == "" || !rollbackProven(row, removeFailedBuildCleanup(f.projectID)) {
		t.Fatalf("row %+v, want FAILED again with its removal proven", row)
	}
	if len(host.removed) != 1 {
		t.Fatalf("removals %v, want the failed build removed once", host.removed)
	}
	host.failWith = nil
	f.now = f.now.Add(RetryCooldown + time.Second)
	if resp, err := f.retry(); err != nil || resp.Status != rowActive {
		t.Fatalf("second retry: %+v %v", resp, err)
	}
}

func TestASingleHostRollbackThatDidNotFinishIsNotRetried(t *testing.T) {
	f, host := newHostRetryFixture(t, errors.New("remove container: busy"))
	host.failWith = nil

	if _, err := f.retry(); !errors.Is(err, ErrRetryCleanupPending) {
		t.Fatalf("got %v, want ErrRetryCleanupPending: the sweep still has the build to remove", err)
	}
	if f.row(t).Status != rowFailed || host.built != 0 || f.attempts(t) != 0 {
		t.Fatal("a refused retry changed the project or counted an attempt")
	}
}

func TestASingleHostRetryIsCappedLikeAnyOther(t *testing.T) {
	f, _ := newHostRetryFixture(t, nil)
	for i := 0; i < RetryAttemptLimit; i++ {
		if _, err := f.retry(); err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
		f.now = f.now.Add(RetryCooldown + time.Second)
	}
	var limit *RetryLimitError
	if _, err := f.retry(); !errors.As(err, &limit) {
		t.Fatalf("got %v, want *RetryLimitError", err)
	}
}

// The org's plan today sizes the rebuild, as it does on Kubernetes and for a create: the plan stored on the
// project when it first failed may be long out of date.
func TestASingleHostRetryIsSizedByTheOrgsPlanNow(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil
	setOrgTier(f.svc, "org1", domain.Free)
	f.change(t, func(row *domain.DatabaseInstance) { row.Tier = domain.Standard })

	if _, err := f.retry(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got := f.row(t).Tier; got != domain.Free {
		t.Fatalf("rebuilt on plan %s, want the org's current plan %s", got, domain.Free)
	}
}

// The budget is charged for the size the rebuild gets, which is the org's plan now, recorded before the
// project leaves FAILED so the write that admits the move counts that size and not the old plan's.
func TestASingleHostRetryReservesTheSizeOfTheOrgsPlanNow(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil
	reserver := &recordingReserver{}
	f.svc.reserver = reserver
	setOrgTier(f.svc, "org1", domain.Free)
	f.change(t, func(row *domain.DatabaseInstance) { row.Tier = domain.Standard })
	plan, _ := config.GetTierConfig(domain.Free)
	want, err := resizeReservation(plan, plan.StorageSize)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.retry(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(reserver.asked) != 1 || reserver.asked[0] != want {
		t.Fatalf("reserved %+v, want one reservation of the Free plan's size %+v", reserver.asked, want)
	}
}

// The budget counts a project's disk from the row's recorded disk, so the retry records the plan's disk on it.
func TestASingleHostRetryRecordsTheDiskOfTheOrgsPlanNow(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil
	setOrgTier(f.svc, "org1", domain.Free)
	f.change(t, func(row *domain.DatabaseInstance) { row.Tier = domain.Standard })
	if err := f.store.UpdateStorageSizeIfStatus(f.projectID, "50Gi", rowFailed); err != nil {
		t.Fatal(err)
	}
	plan, _ := config.GetTierConfig(domain.Free)

	if _, err := f.retry(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got := f.row(t).StorageSize; got != plan.StorageSize {
		t.Fatalf("recorded disk %q, want the Free plan's %q", got, plan.StorageSize)
	}
}

func TestASingleHostRetryWhoseWriteIsRefusedPutsTheRecordedDiskBack(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil
	setOrgTier(f.svc, "org1", domain.Free)
	f.change(t, func(row *domain.DatabaseInstance) { row.Tier = domain.Standard })
	if err := f.store.UpdateStorageSizeIfStatus(f.projectID, "50Gi", rowFailed); err != nil {
		t.Fatal(err)
	}
	f.svc.store = budgetFullStore{f.store}

	if _, err := f.retry(); err == nil {
		t.Fatal("the refused write must refuse the retry")
	}
	if got := f.row(t).StorageSize; got != "50Gi" {
		t.Fatalf("recorded disk %q, want the old 50Gi put back", got)
	}
}

func TestASingleHostRetryWhoseWriteIsRefusedPutsTheReservedSizeBack(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil
	reserver := &recordingReserver{}
	f.svc.reserver = reserver
	f.svc.store = budgetFullStore{f.store}

	if _, err := f.retry(); err == nil {
		t.Fatal("the refused write must refuse the retry")
	}
	if len(reserver.asked) != 1 || len(reserver.restored) != 1 {
		t.Fatalf("asked %d restored %d, want the size reserved and then put back", len(reserver.asked), len(reserver.restored))
	}
}

func TestASingleHostRetryWithAnUnreadablePlanIsRefusedBeforeAnythingChanges(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil
	f.svc.orgStore = nil

	if _, err := f.retry(); !errors.Is(err, ErrOrgTierUnresolved) {
		t.Fatalf("got %v, want ErrOrgTierUnresolved", err)
	}
	if f.row(t).Status != rowFailed || f.attempts(t) != 0 || host.built != 0 {
		t.Fatal("a refused retry changed the project or counted an attempt")
	}
}

func TestASingleHostRetryRefusedAsInvalidLeavesTheProjectFailed(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil
	f.change(t, func(row *domain.DatabaseInstance) { row.PostgresVersion = "9" })

	if _, err := f.retry(); !errors.Is(err, ErrDatabaseRequestInvalid) {
		t.Fatalf("got %v, want ErrDatabaseRequestInvalid", err)
	}
	if f.row(t).Status != rowFailed || f.attempts(t) != 0 || host.built != 0 {
		t.Fatal("a refused retry changed the project or counted an attempt")
	}
}

func TestASingleHostRetryWaitsForTheFailedAttemptsBackupsToBeCleared(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil
	f.svc.SetBackupPurger(nil)

	if _, err := f.retry(); !errors.Is(err, ErrRetryBackupsPending) {
		t.Fatalf("got %v, want ErrRetryBackupsPending", err)
	}
	if f.row(t).Status != rowFailed || f.attempts(t) != 0 || host.built != 0 {
		t.Fatal("a refused retry changed the project or counted an attempt")
	}
}

// The single-host write is pinned to the status the retry read.
type updateMovesFirst struct {
	*storage.FileSystemStore
	move func()
}

func (u updateMovesFirst) UpdateIfStatus(inst *domain.DatabaseInstance, status string) error {
	u.move()
	return u.FileSystemStore.UpdateIfStatus(inst, status)
}

// The retry's write takes the project's slot too, so it is this one that the retry makes.
func (u updateMovesFirst) UpdateIfStatusWithinOrgLimit(inst *domain.DatabaseInstance, status string, maxProjects int) error {
	u.move()
	return u.FileSystemStore.UpdateIfStatusWithinOrgLimit(inst, status, maxProjects)
}

// The plan budget admits the project's move out of FAILED in the store's write, under the org lock (the
// real store: admitStatusChange), so a full budget refuses there, after the attempt was recorded and audited.
type budgetFullStore struct{ *storage.FileSystemStore }

func (budgetFullStore) UpdateIfStatus(*domain.DatabaseInstance, string) error { return budgetRefusal() }

// The retry's write takes the project's slot too, so it is this one that the retry makes.
func (budgetFullStore) UpdateIfStatusWithinOrgLimit(*domain.DatabaseInstance, string, int) error {
	return budgetRefusal()
}

func budgetRefusal() error {
	return &planbudget.Refusal{
		Dimension: "CPU", Need: planbudget.Size{CPUMilli: 2000}, Left: planbudget.Size{CPUMilli: 500}, Budget: planbudget.Size{CPUMilli: 4000},
	}
}

func TestASingleHostRetryRefusedByThePlanBudgetLeavesTheProjectFailedAndAudited(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil
	f.svc.store = budgetFullStore{f.store}

	var refusal *planbudget.Refusal
	if _, err := f.retry(); !errors.As(err, &refusal) {
		t.Fatalf("got %v, want *planbudget.Refusal", err)
	}
	if row := f.row(t); row.Status != rowFailed || row.FailureReason == "" || host.built != 0 {
		t.Fatalf("row %+v built %d, want the project still FAILED with nothing built", row, host.built)
	}
	if got, want := f.auditActions(t), []string{"retry_requested:", "retry_finished:refused"}; !slices.Equal(got, want) {
		t.Fatalf("audit %v, want %v", got, want)
	}
}

func TestASingleHostRetryThatLosesTheRaceIsAuditedAsRefused(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil
	f.svc.store = updateMovesFirst{FileSystemStore: f.store, move: func() {
		f.change(t, func(row *domain.DatabaseInstance) { row.Status, row.CurrentStage = rowActive, domain.StageCompleted })
	}}

	if _, err := f.retry(); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("got %v, want ErrProjectStatusChanged", err)
	}
	if got, want := f.auditActions(t), []string{"retry_requested:", "retry_finished:refused"}; !slices.Equal(got, want) {
		t.Fatalf("audit %v, want %v", got, want)
	}
}
