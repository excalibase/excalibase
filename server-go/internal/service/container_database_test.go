package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-946: a database added to a project container is a database row of its own, in a namespace of its own.

// linkedContainers and linkedInstances are one store seen both ways, as the one Postgres store is.
type (
	linkedContainers = fakestore.LinkedContainers
	linkedInstances  = fakestore.LinkedInstances
)

// containerService is a provisioning service over a container store, with one empty container of org1.
func containerService(t *testing.T, on ...features.Feature) (*ProvisioningService, *storage.FileSystemStore, *k8s.MockClient, string) {
	t.Helper()
	svc, store, mock := setupProvisioningTest(t)
	svc.flags = features.NewStatic(on...)
	containers := linkedContainers{Projects: fakestore.NewProjects(), Instances: store}
	svc.store = linkedInstances{FileSystemStore: store, Containers: containers.Projects}
	svc.SetContainerStore(containers)
	svc.SetBackupPurger(newTestPurger(newFakeObjectDeleter()))
	return svc, store, mock, newContainer(t, containers, "org1")
}

func newContainer(t *testing.T, containers linkedContainers, orgID string) string {
	t.Helper()
	project := &domain.Project{OrgID: orgID, OwnerID: testUser1, Name: "shop", Status: domain.ProjectActive}
	err := containers.Projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		if err := w.CreateProject(context.Background(), project); err != nil {
			return err
		}
		project.Namespace = orgID + "-" + project.ID
		return w.UpdateProject(context.Background(), project)
	})
	if err != nil {
		t.Fatalf("create container: %v", err)
	}
	return project.ID
}

func addToContainer(t *testing.T, svc *ProvisioningService, containerID string) *domain.ProvisioningResponse {
	t.Helper()
	req := addRequestFor(svc, containerID)
	resp, err := svc.AddContainerDatabase(context.Background(), containerID, testUser1, req)
	if err != nil {
		t.Fatalf("add a database to %s: %v", containerID, err)
	}
	return resp
}

// recreateNamespace makes the row's namespace again the way a retry does.
func recreateNamespace(svc *ProvisioningService, row *domain.DatabaseInstance) error {
	containerID, err := svc.databaseNamespaceContainer(context.Background(), row)
	if err != nil {
		return err
	}
	return svc.createNamespace(context.Background(), row, containerID)
}

func namespaceCalls(mock *k8s.MockClient, prefix string) []string {
	var calls []string
	for _, call := range mock.Calls {
		if strings.HasPrefix(call, prefix) {
			calls = append(calls, call)
		}
	}
	return calls
}

func TestSecondDatabaseGetsOwnNamespace(t *testing.T) {
	svc, store, mock, container := containerService(t, features.MultiDatabase)
	first := addToContainer(t, svc, container)

	second := addToContainer(t, svc, container)

	if second.Status != "ACTIVE" || second.ProjectID == first.ProjectID || second.Host == "" {
		t.Fatalf("second %+v, want another ACTIVE database", second)
	}
	row, _ := store.FindByProjectID(second.ProjectID)
	if row == nil || row.Namespace != "org1-"+second.ProjectID || row.Namespace == first.Namespace {
		t.Fatalf("second row %+v, want a namespace of its own (first is in %s)", row, first.Namespace)
	}
	want := "CreateDatabaseNamespace:" + row.Namespace + "/" + container
	if !slices.Contains(mock.Calls, want) {
		t.Fatalf("calls %v, want %s", namespaceCalls(mock, "Create"), want)
	}
	if got := mock.NamespaceLabels[row.Namespace][k8s.ContainerLabelKey]; got != container {
		t.Fatalf("namespace container label %q, want %s", got, container)
	}
	if _, ok := mock.CRDs[row.Namespace+"/"+second.ProjectID+"-postgres"]; !ok {
		t.Fatal("the second database's cluster is not in its own namespace")
	}
	if len(namespaceCalls(mock, "CreateProjectNamespace:")) != 0 {
		t.Fatalf("a container database namespace was made without the fence: %v", mock.Calls)
	}
	held, _ := svc.containers.DatabasesInProject(context.Background(), container)
	if held != 2 {
		t.Fatalf("the container holds %d databases, want 2", held)
	}
}

func TestFirstDatabaseOfAContainerGetsOwnNamespaceWithTheFlagOff(t *testing.T) {
	svc, store, mock, container := containerService(t)

	first := addToContainer(t, svc, container)

	row, _ := store.FindByProjectID(first.ProjectID)
	if row == nil || row.Status != "ACTIVE" || row.Namespace != "org1-"+first.ProjectID {
		t.Fatalf("row %+v, want an ACTIVE database in its own namespace", row)
	}
	if !slices.Contains(mock.Calls, "CreateDatabaseNamespace:"+row.Namespace+"/"+container) {
		t.Fatalf("calls %v", namespaceCalls(mock, "Create"))
	}
	if row.ProjectName != "shop" || row.OwnerID != testUser1 {
		t.Fatalf("row name %q owner %q, want the container's", row.ProjectName, row.OwnerID)
	}
}

func TestSecondDatabaseRefusedWhileFlagOff(t *testing.T) {
	svc, store, mock, container := containerService(t)
	addToContainer(t, svc, container)
	before, _ := store.FindAll()
	madeBefore := len(namespaceCalls(mock, "Create"))

	_, err := svc.AddContainerDatabase(context.Background(), container, testUser1, addPostgres())

	if !errors.Is(err, storage.ErrProjectHasDatabase) {
		t.Fatalf("got %v, want ErrProjectHasDatabase", err)
	}
	after, _ := store.FindAll()
	if len(after) != len(before) || len(namespaceCalls(mock, "Create")) != madeBefore {
		t.Fatal("a refused second database left a row or a namespace")
	}
}

func TestFailedSecondDatabaseRemovesOnlyItsNamespace(t *testing.T) {
	svc, store, mock, container := containerService(t, features.MultiDatabase)
	first := addToContainer(t, svc, container)
	mock.CRDError = errors.New("cluster rejected")

	second, err := svc.AddContainerDatabase(context.Background(), container, testUser1, namedPostgres("second"))

	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if second.Status != "FAILED" || second.FailureReason == "" {
		t.Fatalf("second %+v, want FAILED with its reason", second)
	}
	for _, deleted := range namespaceCalls(mock, "DeleteNamespace:") {
		if deleted != "DeleteNamespace:org1-"+second.ProjectID {
			t.Fatalf("deleted %v, want only the failed database's namespace", namespaceCalls(mock, "DeleteNamespace:"))
		}
	}
	if !mock.Namespaces[first.Namespace] || mock.Namespaces["org1-"+second.ProjectID] {
		t.Fatal("the first database's namespace went with the failed second, or the failed one's stayed")
	}
	if row, _ := store.FindByProjectID(first.ProjectID); row == nil || row.Status != "ACTIVE" {
		t.Fatalf("first row %+v, want it untouched", row)
	}
	if row, _ := store.FindByProjectID(second.ProjectID); row != nil {
		t.Fatalf("failed row %+v, want it gone: the container keeps the reason and the add is made again (EXC-943)", row)
	}
	if kept, _ := svc.containers.FindProject(context.Background(), container); kept == nil || !strings.Contains(kept.AddFailureReason, "cluster rejected") {
		t.Fatalf("container %+v, want the reason of the failed add", kept)
	}
}

func TestAddContainerDatabaseToAnUnknownOrClosedContainerIsNotFound(t *testing.T) {
	svc, store, mock, container := containerService(t, features.MultiDatabase)
	containers := svc.containers.(linkedContainers)
	closing := newContainer(t, containers, "org1")
	err := containers.Projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.UpdateProject(context.Background(), &domain.Project{ID: closing, OrgID: "org1", Name: "shop", Status: domain.ProjectPendingDeletion})
	})
	if err != nil {
		t.Fatalf("close container: %v", err)
	}
	claims := &countingClaimer{}
	svc.SetOperationClaimer(claims)
	for name, id := range map[string]string{"unknown": "prj-zzzzzzzzzzzz", "closing": closing, "a database id": "proj-abc", "empty": ""} {
		if _, err := svc.AddContainerDatabase(context.Background(), id, testUser1, addPostgres()); !errors.Is(err, ErrProjectNotFound) {
			t.Errorf("%s: got %v, want ErrProjectNotFound", name, err)
		}
	}
	if taken, _ := claims.counts(); taken != 0 {
		t.Fatalf("%d leases were taken for containers that take no database: they are refused before anything is prepared", taken)
	}
	if rows, _ := store.FindAll(); len(rows) != 0 || len(mock.Namespaces) != 0 {
		t.Fatalf("a refused add left %d rows and namespaces %v (container %s)", len(rows), mock.Namespaces, container)
	}
}

func TestAddContainerDatabaseTakesOnlyDatabaseSettings(t *testing.T) {
	svc, _, _, container := containerService(t, features.MultiDatabase)
	for name, req := range map[string]domain.ProvisioningRequest{
		"org":         {OrgID: "org2", DBType: domain.PostgreSQL, PostgresVersion: "17"},
		"no database": {NoDatabase: true},
	} {
		if _, err := svc.AddContainerDatabase(context.Background(), container, testUser1, req); !errors.Is(err, ErrAddDatabaseRequest) {
			t.Errorf("%s: got %v, want ErrAddDatabaseRequest", name, err)
		}
	}
	if _, err := svc.AddContainerDatabase(context.Background(), container, testUser1, domain.ProvisioningRequest{DBType: domain.PostgreSQL}); !errors.Is(err, ErrDatabaseRequestInvalid) {
		t.Fatalf("no version: got %v, want ErrDatabaseRequestInvalid", err)
	}
}

func TestAddContainerDatabaseNeedsAContainerStore(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	if _, err := svc.AddContainerDatabase(context.Background(), "prj-aaaaaaaaaaaa", testUser1, addPostgres()); !errors.Is(err, errStoreCannotAddDatabase) {
		t.Fatalf("got %v, want the store refusal", err)
	}
}

func TestAContainerStubIsFilledInItsOwnNamespace(t *testing.T) {
	svc, store, mock, container := containerService(t, features.MultiDatabase)
	stub := createWithoutDatabase(t, svc)
	stubRow, _ := store.FindByProjectID(stub.ProjectID)
	containers := svc.containers.(linkedContainers)
	err := containers.Projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.InsertDatabase(context.Background(), stubRow, container)
	})
	if err != nil {
		t.Fatalf("link the stub: %v", err)
	}

	resp := addToContainer(t, svc, container)

	if resp.ProjectID != stub.ProjectID || resp.NoDatabase || resp.Status != "ACTIVE" {
		t.Fatalf("resp %+v, want the stub %s filled", resp, stub.ProjectID)
	}
	if made := namespaceCalls(mock, "CreateDatabaseNamespace:"); len(made) != 0 {
		t.Fatalf("filling a stub made a namespace: %v", made)
	}
	if _, ok := mock.CRDs[stubRow.Namespace+"/"+stub.ProjectID+"-postgres"]; !ok {
		t.Fatal("the stub's database is not in the stub's namespace")
	}
}

func TestAddContainerDatabaseInBackgroundAnswersWhileItBuilds(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	var build func()
	svc.SetBackgroundRunner(func(f func()) { build = f })

	accepted, err := svc.AddContainerDatabaseInBackground(context.Background(), container, testUser1, addPostgres())
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if accepted.Status != "PROVISIONING" || accepted.Namespace != "org1-"+accepted.ProjectID {
		t.Fatalf("accepted %+v, want PROVISIONING in its own namespace", accepted)
	}
	if build == nil {
		t.Fatal("no build was started")
	}
	build()
	if row, _ := store.FindByProjectID(accepted.ProjectID); row == nil || row.Status != "ACTIVE" {
		t.Fatalf("row %+v, want ACTIVE after the build", row)
	}
}

func TestRetryNamespaceOfAContainerDatabaseIsFencedAgain(t *testing.T) {
	svc, store, mock, container := containerService(t, features.MultiDatabase)
	addToContainer(t, svc, container)
	second := addToContainer(t, svc, container)
	row, _ := store.FindByProjectID(second.ProjectID)
	delete(mock.Namespaces, row.Namespace)
	mock.Calls = nil

	if err := recreateNamespace(svc, row); err != nil {
		t.Fatalf("create: %v", err)
	}
	if !slices.Equal(namespaceCalls(mock, "Create"), []string{"CreateDatabaseNamespace:" + row.Namespace + "/" + container}) {
		t.Fatalf("calls %v, want the database namespace of the container", mock.Calls)
	}
}

// linkLegacy files a project made the old way under a container of its own, as the Postgres store does.
func linkLegacy(t *testing.T, containers linkedContainers, row *domain.DatabaseInstance) string {
	t.Helper()
	project := &domain.Project{OrgID: row.OrgID, Name: row.ProjectName, Namespace: row.Namespace, Status: domain.ProjectActive}
	err := containers.Projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		if err := w.CreateProject(context.Background(), project); err != nil {
			return err
		}
		return w.InsertDatabase(context.Background(), row, project.ID)
	})
	if err != nil {
		t.Fatalf("link %s: %v", row.ProjectID, err)
	}
	return project.ID
}

func TestRetryNamespaceOfAProjectStaysAProjectNamespace(t *testing.T) {
	svc, store, mock, _ := containerService(t, features.MultiDatabase)
	legacy, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "legacy", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	row, _ := store.FindByProjectID(legacy.ProjectID)
	linkLegacy(t, svc.containers.(linkedContainers), row)
	mock.Calls = nil

	if err := recreateNamespace(svc, row); err != nil {
		t.Fatalf("create: %v", err)
	}
	if !slices.Equal(namespaceCalls(mock, "Create"), []string{"CreateProjectNamespace:" + row.Namespace}) {
		t.Fatalf("calls %v, want a project namespace", mock.Calls)
	}
}

func TestRetryNamespaceFailsWhenTheContainerCannotBeRead(t *testing.T) {
	svc, store, mock, container := containerService(t, features.MultiDatabase)
	first := addToContainer(t, svc, container)
	row, _ := store.FindByProjectID(first.ProjectID)
	svc.SetContainerStore(unreadableContainers{svc.containers})
	mock.Calls = nil

	if err := recreateNamespace(svc, row); err == nil {
		t.Fatal("a namespace was made without knowing whose container it belongs to")
	}
	if len(namespaceCalls(mock, "Create")) != 0 {
		t.Fatalf("calls %v, want none", mock.Calls)
	}
}

type unreadableContainers struct{ storage.ProjectWriteStore }

func (unreadableContainers) ProjectForDatabase(context.Context, string) (*domain.Project, error) {
	return nil, errors.New("platform database is down")
}

func TestAddContainerDatabaseHoldsItsLeaseUntilTheBuildEnds(t *testing.T) {
	svc, _, _, container := containerService(t, features.MultiDatabase)
	var build func()
	svc.SetBackgroundRunner(func(f func()) { build = f })
	accepted, err := svc.AddContainerDatabaseInBackground(context.Background(), container, testUser1, addPostgres())
	if err != nil {
		t.Fatalf("add: %v", err)
	}

	if _, claimed, _ := svc.claimer().Claim(context.Background(), accepted.ProjectID, OperationDeletion); claimed {
		t.Fatal("a database still being built could be claimed by another operation")
	}
	build()
	release, claimed, _ := svc.claimer().Claim(context.Background(), accepted.ProjectID, OperationDeletion)
	if !claimed {
		t.Fatal("the lease outlived the build")
	}
	release()
}

func TestAddContainerDatabaseIsRefusedForASuspendedOrg(t *testing.T) {
	svc, store, mock, container := containerService(t, features.MultiDatabase)
	svc.SetOrgGuard(orgguard.New(store, func(context.Context) (map[string]bool, error) {
		return map[string]bool{"org1": true}, nil
	}))

	if _, err := svc.AddContainerDatabase(context.Background(), container, testUser1, addPostgres()); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("got %v, want ErrOrgSuspended", err)
	}
	if rows, _ := store.FindAll(); len(rows) != 0 || len(mock.Namespaces) != 0 {
		t.Fatal("a suspended org's add left a row or a namespace")
	}
}

// everyIDIsAContainer answers every lookup with the same container, as a store that did not check the id would.
type everyIDIsAContainer struct {
	storage.ProjectWriteStore
	container string
}

func (e everyIDIsAContainer) FindProject(ctx context.Context, _ string) (*domain.Project, error) {
	return e.ProjectWriteStore.FindProject(ctx, e.container)
}

func TestAddContainerDatabaseNeverTakesADatabaseIdForAContainer(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	svc.SetContainerStore(everyIDIsAContainer{ProjectWriteStore: svc.containers, container: container})

	for _, id := range []string{"proj-abc", "db-abc", container + "x", ""} {
		if _, err := svc.AddContainerDatabase(context.Background(), id, testUser1, addPostgres()); !errors.Is(err, ErrProjectNotFound) {
			t.Errorf("%q: got %v, want ErrProjectNotFound", id, err)
		}
	}
	if rows, _ := store.FindAll(); len(rows) != 0 {
		t.Fatalf("%d rows were written under an id that names no container", len(rows))
	}
}

func TestAStubSeenOnlyInsideTheTransactionIsNeverFilledByTheNewRowPath(t *testing.T) {
	svc, store, mock, container := containerService(t, features.MultiDatabase)
	containers := svc.containers.(linkedContainers)
	stub := &domain.DatabaseInstance{ProjectID: "proj-stub", OrgID: "org1", Namespace: "org1-proj-stub", NoDatabase: true, Status: "ACTIVE"}
	err := containers.Projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.InsertDatabase(context.Background(), stub, container)
	})
	if err != nil {
		t.Fatalf("link the stub: %v", err)
	}
	claims := &countingClaimer{}
	svc.SetOperationClaimer(claims)

	_, err = svc.AddContainerDatabase(context.Background(), container, testUser1, addPostgres())

	if !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("got %v, want the add told to try again", err)
	}
	if rows, _ := store.FindAll(); len(rows) != 0 || len(mock.Namespaces) != 0 {
		t.Fatalf("rows %d namespaces %v, want nothing built", len(rows), mock.Namespaces)
	}
	if taken, released := claims.counts(); taken != released {
		t.Fatalf("claims taken %d released %d", taken, released)
	}
	if held, _ := containers.DatabasesInProject(context.Background(), container); held != 1 {
		t.Fatalf("the container holds %d rows, want the stub alone: the transaction was not rolled back", held)
	}
}

// unrecordedFailures is a container store that cannot write an add's failure on the container.
type unrecordedFailures struct{ linkedContainers }

func (u unrecordedFailures) WithV2Writer(ctx context.Context, fn func(storage.ProjectWriter) error) error {
	return u.linkedContainers.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return fn(silentWriter{w}) })
}

type silentWriter struct{ storage.ProjectWriter }

func (w silentWriter) RecordAddFailure(ctx context.Context, containerID, reason string) error {
	if reason == "" {
		return w.ProjectWriter.RecordAddFailure(ctx, containerID, reason)
	}
	return errors.New("platform database is down")
}

// A failed add whose reason could not be written on the container keeps its FAILED row, so nothing is
// lost; that row is retried in a namespace fenced to the container again.
func TestRetryOfAFailedContainerDatabaseRebuildsItInAFencedNamespace(t *testing.T) {
	svc, store, mock, container := containerService(t, features.MultiDatabase)
	svc.SetContainerStore(unrecordedFailures{svc.containers.(linkedContainers)})
	ledger := fakestore.NewRetryLedger()
	deleter := newFakeObjectDeleter()
	svc.SetFailedRetry(ledger, ledger)
	svc.SetBackupPurger(newTestPurger(deleter))
	svc.SetBackupCredentials(newTestIssuer(t, &recordingMinter{}, deleter))
	addToContainer(t, svc, container)
	mock.CRDError = errors.New("cluster rejected")
	failed, err := svc.AddContainerDatabase(context.Background(), container, testUser1, namedPostgres("second"))
	mock.CRDError = nil
	if err != nil || failed.Status != rowFailed {
		t.Fatalf("setup: %+v %v", failed, err)
	}
	mock.Calls = nil

	resp, err := svc.RetryFailedProject(context.Background(), failed.ProjectID, testUser1, "")

	if err != nil || resp.Status != rowActive {
		t.Fatalf("retry: %+v %v", resp, err)
	}
	fenced := namespaceCalls(mock, "CreateDatabaseNamespace:")
	if !slices.Equal(fenced, []string{"CreateDatabaseNamespace:org1-" + failed.ProjectID + "/" + container}) || len(namespaceCalls(mock, "CreateProjectNamespace:")) != 0 {
		t.Fatalf("calls %v, want the retry to fence the namespace to the container again", mock.Calls)
	}
	if row, _ := store.FindByProjectID(failed.ProjectID); row == nil || row.Status != rowActive {
		t.Fatalf("row %+v, want ACTIVE", row)
	}
}

// containerHoldingStore is a platform store that holds containers, as the Postgres store does.
type containerHoldingStore struct {
	storage.InstanceStore
	storage.ProjectReader
}

func TestANamespaceIsNeverRecreatedWhileTheContainersAreNotWired(t *testing.T) {
	svc, store, mock := setupProvisioningTest(t)
	row := &domain.DatabaseInstance{ProjectID: "proj-abc", OrgID: "org1", Namespace: "org1-proj-abc"}
	if containerID, err := svc.databaseNamespaceContainer(context.Background(), row); err != nil || containerID != "" {
		t.Fatalf("a store that holds no containers: %q %v, want a project namespace", containerID, err)
	}

	svc.store = containerHoldingStore{InstanceStore: store, ProjectReader: fakestore.NewProjects()}
	if _, err := svc.databaseNamespaceContainer(context.Background(), row); !errors.Is(err, errContainersNotWired) {
		t.Fatalf("got %v, want the unwired containers refused", err)
	}
	if len(namespaceCalls(mock, "Create")) != 0 {
		t.Fatalf("calls %v", mock.Calls)
	}
}

func TestARetryThatCannotReadTheContainerMakesAndRemovesNothing(t *testing.T) {
	svc, store, mock, container := containerService(t, features.MultiDatabase)
	svc.SetContainerStore(unrecordedFailures{svc.containers.(linkedContainers)})
	ledger := fakestore.NewRetryLedger()
	deleter := newFakeObjectDeleter()
	svc.SetFailedRetry(ledger, ledger)
	svc.SetBackupPurger(newTestPurger(deleter))
	svc.SetBackupCredentials(newTestIssuer(t, &recordingMinter{}, deleter))
	addToContainer(t, svc, container)
	mock.CRDError = errors.New("cluster rejected")
	failed, err := svc.AddContainerDatabase(context.Background(), container, testUser1, namedPostgres("second"))
	mock.CRDError = nil
	if err != nil || failed.Status != rowFailed {
		t.Fatalf("setup: %+v %v", failed, err)
	}
	before, _ := store.FindByProjectID(failed.ProjectID)
	svc.SetContainerStore(unreadableContainers{svc.containers})
	mock.Calls = nil

	ours, err := svc.makeRetryNamespace(context.Background(), before)

	if err == nil || ours {
		t.Fatalf("ours %v err %v, want a failure that leaves nothing of the retry's to undo", ours, err)
	}
	after, _ := store.FindByProjectID(failed.ProjectID)
	if len(namespaceCalls(mock, "Create")) != 0 || after.RollbackLog != before.RollbackLog {
		t.Fatalf("calls %v, rollback log %q, want nothing made or recorded", mock.Calls, after.RollbackLog)
	}
}

func TestARefusedSecondDatabaseMintsNoBackupCredential(t *testing.T) {
	svc, _, _, container := containerService(t)
	deleter := newFakeObjectDeleter()
	minter := &recordingMinter{}
	svc.SetBackupCredentials(newTestIssuer(t, minter, deleter))
	addToContainer(t, svc, container)
	minted := len(minter.minted())
	claims := &countingClaimer{}
	svc.SetOperationClaimer(claims)

	if _, err := svc.AddContainerDatabase(context.Background(), container, testUser1, addPostgres()); !errors.Is(err, storage.ErrProjectHasDatabase) {
		t.Fatalf("got %v, want ErrProjectHasDatabase", err)
	}
	if taken, _ := claims.counts(); len(minter.minted()) != minted || taken != 0 {
		t.Fatalf("minted %d more credentials and took %d leases for a refused add", len(minter.minted())-minted, taken)
	}
}

func TestTheEarlyCountLeavesOutWhatTheStoreLeavesOut(t *testing.T) {
	svc, store, _, container := containerService(t)
	containers := svc.containers.(linkedContainers)
	replicaContainer := newContainer(t, containers, "org1")
	rows := map[string][]*domain.DatabaseInstance{
		container: {
			{ProjectID: "proj-live", OrgID: "org1", Status: "ACTIVE"},
			{ProjectID: "proj-going", OrgID: "org1", Status: string(domain.StatusDeleting)},
			{ProjectID: "proj-purging", OrgID: "org1", Status: string(domain.StatusBackupsPendingDelete)},
		},
		replicaContainer: {{ProjectID: "proj-replica", OrgID: "org1", Status: "ACTIVE", Kind: domain.KindReadReplica}},
	}
	for id, held := range rows {
		for _, row := range held {
			err := containers.Projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
				return w.InsertDatabase(context.Background(), row, id)
			})
			if err != nil || store.Create(row) != nil {
				t.Fatalf("seed %s: %v", row.ProjectID, err)
			}
		}
	}
	for id, want := range map[string]int{container: 1, replicaContainer: 0} {
		stub, held, err := svc.databasesOf(context.Background(), id)
		if err != nil || stub != "" || held != want {
			t.Errorf("%s: stub %q held %d err %v, want %d databases", id, stub, held, err, want)
		}
	}
}

// namedPostgres is a Postgres add that names the database, as every add beside another database does.
func namedPostgres(name string) domain.ProvisioningRequest {
	req := addPostgres()
	req.ProjectName = name
	return req
}

// addRequestFor is a Postgres add to the container: beside another database it is named, as the add route requires.
func addRequestFor(svc *ProvisioningService, containerID string) domain.ProvisioningRequest {
	req := addPostgres()
	if svc.containers != nil {
		if _, held, _ := svc.databasesOf(context.Background(), containerID); held > 0 {
			req.ProjectName = fmt.Sprintf("db-%d", held+1)
		}
	}
	return req
}
