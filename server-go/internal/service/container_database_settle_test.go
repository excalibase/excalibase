package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-943: a project is created empty and a database is added to it. A failed add leaves the project
// empty with the reason on it.

type containerAddFixture struct {
	svc        *ProvisioningService
	store      *storage.FileSystemStore
	mock       *k8s.MockClient
	containers *fakestore.Projects
	linked     linkedContainers
	container  *domain.Project
}

func newContainerAddFixture(t *testing.T) *containerAddFixture {
	t.Helper()
	svc, store, mock, id := containerService(t)
	linked := svc.containers.(linkedContainers)
	f := &containerAddFixture{svc: svc, store: store, mock: mock, containers: linked.Projects, linked: linked}
	f.container = f.reread(t, id)
	return f
}

func (f *containerAddFixture) emptyContainer(t *testing.T) *domain.Project {
	t.Helper()
	return f.reread(t, newContainer(t, f.linked, "org1"))
}

func (f *containerAddFixture) add(req domain.ProvisioningRequest) (*domain.ProvisioningResponse, error) {
	return f.svc.AddContainerDatabase(context.Background(), f.container.ID, "user-caller", req)
}

func (f *containerAddFixture) reread(t *testing.T, ids ...string) *domain.Project {
	t.Helper()
	id := f.containerID(ids)
	found, err := f.containers.FindProject(context.Background(), id)
	if err != nil {
		t.Fatalf("the container is gone: %v", err)
	}
	return found
}

func (f *containerAddFixture) containerID(ids []string) string {
	if len(ids) > 0 {
		return ids[0]
	}
	return f.container.ID
}

func (f *containerAddFixture) databases(t *testing.T) int {
	t.Helper()
	count, err := f.containers.DatabasesInProject(context.Background(), f.container.ID)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

// useHost swaps in the single-host provisioner stand-in.
func (f *containerAddFixture) useHost(failWith, rollbackErr error) *hostProvisioner {
	host := &hostProvisioner{failWith: failWith, removeIs: rollbackErr}
	f.svc.factory = provisioner.NewFactory(host)
	f.svc.SetDefaultDeploymentMode(domain.ModeDocker)
	f.svc.SetBackupSchedules(newRecordingSchedules())
	return host
}

func TestCreateEmptyProjectThenAddDatabase(t *testing.T) {
	f := newContainerAddFixture(t)

	resp, err := f.add(addPostgres())
	if err != nil {
		t.Fatalf("add database: %v", err)
	}
	if resp.Status != "ACTIVE" || resp.Host == "" || resp.ProjectID == f.container.ID {
		t.Fatalf("response %+v, want an ACTIVE database under its own id", resp)
	}
	row, _ := f.store.FindByProjectID(resp.ProjectID)
	if row == nil || row.Status != "ACTIVE" || row.NoDatabase || row.OrgID != "org1" || row.OwnerID != "user-caller" || row.ProjectName != "shop" {
		t.Fatalf("row %+v, want the database recorded in the project's org, under its name and the caller", row)
	}
	if held, err := f.containers.ProjectForDatabase(context.Background(), resp.ProjectID); err != nil || held.ID != f.container.ID {
		t.Fatalf("the database is not in the project: %v %v", held, err)
	}
	if want := "org1-" + resp.ProjectID; row.Namespace != want || !f.mock.Namespaces[want] {
		t.Fatalf("namespace %q, want the database's own namespace %q created", row.Namespace, want)
	}
	if f.mock.Namespaces[f.container.Namespace] {
		t.Fatal("the add touched the project's apps namespace")
	}
}

// EXC-1542: removing a database that could not be added stops what stands under its own id, never the project it was
// meant for, whose apps run beside it.
func TestAFailedAddStopsNothingOfItsProject(t *testing.T) {
	f := newContainerAddFixture(t)
	first, err := f.add(addPostgres())
	if err != nil || first.Status != "ACTIVE" {
		t.Fatalf("setup: %+v %v", first, err)
	}
	stopper := &recordingStopper{pauser: &stoppingPauser{}}
	f.svc.SetProjectWorkloadStopper(stopper)
	f.mock.CRDError = errors.New("cluster rejected")

	failed, err := f.add(addRequestFor(f.svc, f.container.ID))
	if err != nil || failed.Status != string(domain.StageFailed) {
		t.Fatalf("setup: %+v %v, want a failed add", failed, err)
	}
	if !slices.Equal(stopper.stops, []string{failed.ProjectID}) {
		t.Fatalf("stopped %v, want only the failed database %s: %s and the project %s run on", stopper.stops, failed.ProjectID, first.ProjectID, f.container.ID)
	}
}

// The container already holds its org slot: an org at its project limit still adds a database to it.
func TestAddDatabaseToTheOnlySlotOfAFreeOrgIsAdmitted(t *testing.T) {
	f := newContainerAddFixture(t)
	if _, err := f.svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "takes the slot", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17",
	}); err != nil {
		t.Fatalf("fill the org's one slot: %v", err)
	}
	if resp, err := f.add(addPostgres()); err != nil || resp.Status != "ACTIVE" {
		t.Fatalf("add into the project that already holds a slot: %+v %v", resp, err)
	}
}

func TestFailedAddLeavesTheContainerEmptyAndRetryable(t *testing.T) {
	f := newContainerAddFixture(t)
	vault := f.svc.vault.(*fakeVault)
	f.mock.CRDError = errors.New("cluster rejected")

	resp, err := f.add(addPostgres())
	if err != nil {
		t.Fatalf("add database: %v", err)
	}
	if resp.Status != string(domain.StageFailed) || !strings.Contains(resp.FailureReason, "cluster rejected") {
		t.Fatalf("response %+v, want the failure named", resp)
	}
	if row, _ := f.store.FindByProjectID(resp.ProjectID); row != nil {
		t.Fatalf("the failed add left its row: %+v", row)
	}
	container := f.reread(t)
	if container.Status != domain.ProjectActive || !strings.Contains(container.AddFailureReason, "cluster rejected") || container.AddFailureAt == nil {
		t.Fatalf("container %+v, want ACTIVE with the reason kept", container)
	}
	if f.databases(t) != 0 {
		t.Fatal("the project still holds the failed database")
	}
	if f.mock.Namespaces["org1-"+resp.ProjectID] {
		t.Fatal("the failed database's namespace was left behind")
	}
	for path := range vault.all() {
		if strings.Contains(path, resp.ProjectID) {
			t.Fatalf("the failed add left a secret at %s", path)
		}
	}

	f.mock.CRDError = nil
	if again, err := f.add(addPostgres()); err != nil || again.Status != "ACTIVE" {
		t.Fatalf("retry: %+v %v", again, err)
	}
	if container := f.reread(t); container.AddFailureReason != "" || container.AddFailureAt != nil {
		t.Fatalf("the next add left the old failure on the project: %+v", container)
	}
}

func TestFailedAddClearsWhatItArchived(t *testing.T) {
	f := newContainerAddFixture(t)
	deleter := newFakeObjectDeleter("anything/cloud/wals/0001/000000010000000000000001.gz")
	f.svc.SetBackupPurger(newTestPurger(deleter))
	f.mock.CRDError = errors.New("cluster rejected")
	if _, err := f.add(addPostgres()); err != nil {
		t.Fatal(err)
	}
	if deleter.listCalls == 0 {
		t.Fatal("the failed add did not clear its backup prefix")
	}
}

// A removal that cannot finish keeps the row, in a deletion status a delete resumes from; nothing is lost track of.
func TestFailedAddWhoseRemovalStopsKeepsTheRowForADelete(t *testing.T) {
	f := newContainerAddFixture(t)
	f.useHost(errors.New("container did not become healthy"), errors.New("docker is down"))

	resp, err := f.add(addPostgres())
	if err != nil {
		t.Fatal(err)
	}
	row, _ := f.store.FindByProjectID(resp.ProjectID)
	if row == nil || !domain.IsDeletionStatus(row.Status) || row.DeletionError == "" {
		t.Fatalf("row %+v, want it kept in a deletion status with the step that stopped", row)
	}
	if container := f.reread(t); !strings.Contains(container.AddFailureReason, "did not become healthy") {
		t.Fatalf("the project does not say why the add failed: %+v", container)
	}
}

// claimingProvisioner stands in for a build a teardown takes over: the row is claimed for deletion, then the build fails.
type claimingProvisioner struct {
	hostProvisioner
	store storage.InstanceStore
}

func (c *claimingProvisioner) Provision(_ context.Context, req domain.ProvisioningRequest, _ config.TierConfig, _ provisioner.StageCallback) (*provisioner.ProvisioningResult, error) {
	row, err := c.store.FindByProjectID(req.ProjectName)
	if err != nil {
		return nil, err
	}
	row.Status = string(domain.StatusDeleting)
	if err := c.store.Update(row); err != nil {
		return nil, err
	}
	return nil, errors.New("the build was stopped")
}

func TestFailedAddAfterTeardownClaimDoesNothing(t *testing.T) {
	f := newContainerAddFixture(t)
	deleter := newFakeObjectDeleter()
	f.svc.SetBackupPurger(newTestPurger(deleter))
	f.useHost(nil, nil)
	f.svc.factory = provisioner.NewFactory(&claimingProvisioner{store: f.store})

	resp, err := f.add(addPostgres())
	if err != nil {
		t.Fatal(err)
	}
	row, _ := f.store.FindByProjectID(resp.ProjectID)
	if row == nil || row.Status != string(domain.StatusDeleting) || row.DeletionError != "" {
		t.Fatalf("row %+v, want it left as the teardown that claimed it had it", row)
	}
	if container := f.reread(t); container.AddFailureReason != "" {
		t.Fatalf("a claimed row's failure was written on the project: %+v", container)
	}
	if deleter.listCalls != 0 {
		t.Fatal("the build purged backups of a row a teardown owns")
	}
}

func TestAddDatabaseOnASingleHost(t *testing.T) {
	f := newContainerAddFixture(t)
	host := f.useHost(nil, nil)

	resp, err := f.add(addPostgres())
	if err != nil || resp.Status != "ACTIVE" {
		t.Fatalf("add on a single host: %+v %v", resp, err)
	}
	row, _ := f.store.FindByProjectID(resp.ProjectID)
	if row.DeploymentMode != domain.ModeDocker || host.built != 1 {
		t.Fatalf("row mode %s, built %d: want one container database", row.DeploymentMode, host.built)
	}

	failing := newContainerAddFixture(t)
	failedHost := failing.useHost(errors.New("container did not become healthy"), nil)
	failed, err := failing.add(addPostgres())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(failedHost.removed, failed.ProjectID) || failing.databases(t) != 0 || failing.reread(t).AddFailureReason == "" {
		t.Fatalf("a failed single-host add: removed %v, %d databases, container %+v", failedHost.removed, failing.databases(t), failing.reread(t))
	}
}

func (f *containerAddFixture) interruptedAdd(t *testing.T, id string) {
	t.Helper()
	f.buildingIn(t, f.container.ID, &domain.DatabaseInstance{ProjectID: id})
}

// buildingIn writes a database row still PROVISIONING into a container, as a build that died left it.
func (f *containerAddFixture) buildingIn(t *testing.T, containerID string, inst *domain.DatabaseInstance) {
	t.Helper()
	ctx := context.Background()
	inst.ProjectName, inst.OrgID, inst.OwnerID, inst.DBType = "shop", "org1", testUser1, domain.PostgreSQL
	inst.DeploymentMode, inst.Namespace = domain.ModeDocker, "org1-"+inst.ProjectID
	inst.Status, inst.CurrentStage = domain.StatusProvisioning, domain.StageWaitingForReady
	err := f.linked.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		_, err := w.InsertContainerDatabase(ctx, inst, containerID, false)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedContainerAddIsRecovered(t *testing.T) {
	f := newContainerAddFixture(t)
	host := f.useHost(nil, nil)
	vault := f.svc.vault.(*fakeVault)
	f.interruptedAdd(t, "proj-cut")
	vault.file("projects/proj-cut/credentials/excalibase_app", map[string]string{"password": "x"})
	if err := f.store.Create(&domain.DatabaseInstance{ProjectID: "proj-bare", OrgID: "org1", Status: domain.StatusProvisioning}); err != nil {
		t.Fatal(err)
	}
	legacy, replicaHome := f.emptyContainer(t), f.emptyContainer(t)
	f.buildingIn(t, legacy.ID, &domain.DatabaseInstance{ProjectID: "proj-legacy"})
	f.containers.MarkLegacy(legacy.ID)
	f.buildingIn(t, replicaHome.ID, &domain.DatabaseInstance{ProjectID: "proj-replica", Kind: domain.KindReadReplica, SourceProjectID: "proj-src"})

	recovered := f.svc.RecoverInterruptedContainerAdds(context.Background())
	if !slices.Equal(recovered, []string{"proj-cut"}) {
		t.Fatalf("recovered %v, want the project's interrupted add only", recovered)
	}
	if row, _ := f.store.FindByProjectID("proj-cut"); row != nil {
		t.Fatalf("the interrupted add's row is still there: %+v", row)
	}
	if !slices.Contains(host.removed, "proj-cut") {
		t.Fatal("what the interrupted add built was not removed")
	}
	if _, ok := vault.filed("projects/proj-cut/credentials/excalibase_app"); ok {
		t.Fatal("the interrupted add's database login survived")
	}
	if container := f.reread(t); container.AddFailureReason != AddInterruptedReason {
		t.Fatalf("container %+v, want the interruption named", container)
	}
	for _, other := range []string{"proj-bare", "proj-legacy", "proj-replica"} {
		if row, _ := f.store.FindByProjectID(other); row == nil || row.Status != domain.StatusProvisioning {
			t.Fatalf("%s is not an add into a project made by the API, and was touched: %+v", other, row)
		}
	}
}

func TestRecoveryLeavesALiveBuildOnAnotherReplica(t *testing.T) {
	f := newContainerAddFixture(t)
	host := f.useHost(nil, nil)
	f.interruptedAdd(t, "proj-live")
	release, claimed, err := f.svc.claimer().Claim(context.Background(), "proj-live", OperationAddDatabase)
	if err != nil || !claimed {
		t.Fatalf("hold the build's lease: %v %v", claimed, err)
	}
	defer release()

	if recovered := f.svc.RecoverInterruptedContainerAdds(context.Background()); len(recovered) != 0 {
		t.Fatalf("recovered %v while the build's lease is held", recovered)
	}
	if row, _ := f.store.FindByProjectID("proj-live"); row == nil || len(host.removed) != 0 {
		t.Fatal("a live build was torn down")
	}
}

// A recovery whose removal stops is not counted as recovered, and keeps the row.
func TestRecoveryThatCannotRemoveTheBuildKeepsTheRow(t *testing.T) {
	f := newContainerAddFixture(t)
	f.useHost(nil, errors.New("docker is down"))
	f.interruptedAdd(t, "proj-stuck")
	if recovered := f.svc.RecoverInterruptedContainerAdds(context.Background()); len(recovered) != 0 {
		t.Fatalf("recovered %v", recovered)
	}
	if row, _ := f.store.FindByProjectID("proj-stuck"); row == nil {
		t.Fatal("the row went although its container could not be removed")
	}
}

// A deploy can stop the pod that held a build after the new one looked, so the look is repeated.
func TestContainerAddRecoveryRunsAgainAndStopsOnCancel(t *testing.T) {
	f := newContainerAddFixture(t)
	f.useHost(nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		f.svc.RunContainerAddRecovery(ctx, 5*time.Millisecond)
	}()
	// Cut short after the loop's first look: only a later pass can find it.
	time.Sleep(20 * time.Millisecond)
	f.interruptedAdd(t, "proj-late")
	gone := func() bool {
		row, _ := f.store.FindByProjectID("proj-late")
		return row == nil
	}
	for deadline := time.Now().Add(5 * time.Second); !gone(); {
		if time.Now().After(deadline) {
			t.Fatal("an add interrupted after the first pass was never recovered")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the recovery loop outlived its context")
	}
}

func TestContainerAddRecoveryLooksAtOnce(t *testing.T) {
	f := newContainerAddFixture(t)
	f.useHost(nil, nil)
	f.interruptedAdd(t, "proj-boot")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.svc.RunContainerAddRecovery(ctx, time.Hour)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if row, _ := f.store.FindByProjectID("proj-boot"); row == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the first look waited for the interval")
		}
	}
}
