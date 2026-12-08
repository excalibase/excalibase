//go:build integration

package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// EXC-946 against a real platform database: the container, its databases and their namespaces are
// the store's own rows, and the second database is admitted by the store under the org lock.

func containerServiceOn(t *testing.T, pg *postgres.Store, on ...features.Feature) (*ProvisioningService, *k8s.MockClient) {
	t.Helper()
	mock := k8s.NewMockClient()
	mock.WildcardPodReady = true
	mock.AutoReconcileClusters = true
	mock.Capacity = roomyNodes(5)
	mock.WildcardSecret = map[string][]byte{"username": []byte("app"), "password": []byte("testpassword123"), "dbname": []byte("app")}
	svc := NewProvisioningService(pg, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, "")), mock)
	svc.SetOrgStore(testOrgs())
	svc.SetVault(newFakeVault())
	withBackupTarget(t, svc)
	svc.flags = features.NewStatic(on...)
	svc.SetContainerStore(pg)
	return svc, mock
}

func pgContainer(t *testing.T, pg *postgres.Store, orgID string) *domain.Project {
	t.Helper()
	project := &domain.Project{OrgID: orgID, OwnerID: testUser1, Name: "shop", Status: domain.ProjectActive}
	err := pg.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		if err := w.CreateProject(context.Background(), project); err != nil {
			return err
		}
		project.Namespace = orgID + "-" + project.ID
		return w.UpdateProject(context.Background(), project)
	})
	if err != nil {
		t.Fatalf("create container: %v", err)
	}
	return project
}

func TestContainerDatabasesOnARealPlatformDatabase(t *testing.T) {
	pg := pgstore.New(t)
	svc, mock := containerServiceOn(t, pg)
	container := pgContainer(t, pg, "org1")
	first := addToContainer(t, svc, container.ID)

	if _, err := svc.AddContainerDatabase(context.Background(), container.ID, "user-1", addPostgres()); !errors.Is(err, storage.ErrProjectHasDatabase) {
		t.Fatalf("flag off: got %v, want ErrProjectHasDatabase", err)
	}
	if made := namespaceCalls(mock, "CreateDatabaseNamespace:"); len(made) != 1 {
		t.Fatalf("namespaces made %v, want only the first database's", made)
	}

	svc.flags = features.NewStatic(features.MultiDatabase)
	second := addToContainer(t, svc, container.ID)

	firstRow, _ := pg.FindByProjectID(first.ProjectID)
	secondRow, _ := pg.FindByProjectID(second.ProjectID)
	if firstRow.Status != rowActive || secondRow.Status != rowActive || firstRow.Namespace == secondRow.Namespace {
		t.Fatalf("rows %+v / %+v, want two ACTIVE databases in two namespaces", firstRow, secondRow)
	}
	if secondRow.Namespace != "org1-"+second.ProjectID || mock.NamespaceLabels[secondRow.Namespace][k8s.ContainerLabelKey] != container.ID {
		t.Fatalf("second namespace %s labels %v", secondRow.Namespace, mock.NamespaceLabels[secondRow.Namespace])
	}
	owner, err := pg.ProjectForDatabase(context.Background(), second.ProjectID)
	if err != nil || owner.ID != container.ID {
		t.Fatalf("container of the second database: %+v %v", owner, err)
	}
	stored, _ := pg.FindProject(context.Background(), container.ID)
	if stored.Status != domain.ProjectActive || stored.Namespace != container.Namespace || stored.Name != "shop" {
		t.Fatalf("container %+v was driven by its databases", stored)
	}
	if held, _ := pg.DatabasesInProject(context.Background(), container.ID); held != 2 {
		t.Fatalf("container holds %d databases, want 2", held)
	}
	slots, _ := pg.CountOrgProjects("org1")
	if slots != 1 {
		t.Fatalf("org holds %d project slots, want the container's one", slots)
	}

	mock.Calls = nil
	delete(mock.Namespaces, secondRow.Namespace)
	if err := recreateNamespace(svc, secondRow); err != nil {
		t.Fatalf("recreate: %v", err)
	}
	if !slices.Equal(namespaceCalls(mock, "Create"), []string{"CreateDatabaseNamespace:" + secondRow.Namespace + "/" + container.ID}) {
		t.Fatalf("calls %v, want the fenced database namespace", mock.Calls)
	}
}

func TestDeleteDatabaseKeepsItsSiblingAndTheContainer(t *testing.T) {
	pg := pgstore.New(t)
	svc, mock := containerServiceOn(t, pg, features.MultiDatabase)
	container := pgContainer(t, pg, "org1")
	first := addToContainer(t, svc, container.ID)
	second := addToContainer(t, svc, container.ID)
	unprotect(t, pg, second.ProjectID)

	if err := svc.Deprovision(context.Background(), second.ProjectID); err != nil {
		t.Fatalf("delete the second database: %v", err)
	}

	if row, _ := pg.FindByProjectID(second.ProjectID); row != nil {
		t.Fatalf("second row %+v survived its delete", row)
	}
	if mock.Namespaces[second.Namespace] {
		t.Fatal("the deleted database's namespace is still there")
	}
	if row, _ := pg.FindByProjectID(first.ProjectID); row == nil || row.Status != rowActive || !mock.Namespaces[first.Namespace] {
		t.Fatalf("first row %+v, want it and its namespace untouched", row)
	}
	if stored, err := pg.FindProject(context.Background(), container.ID); err != nil || stored.Status != domain.ProjectActive {
		t.Fatalf("container %+v %v, want it ACTIVE", stored, err)
	}
}

func TestSecondDatabaseOfALegacyProjectLeavesItsNamespaceAlone(t *testing.T) {
	pg := pgstore.New(t)
	svc, mock := containerServiceOn(t, pg, features.MultiDatabase)
	legacy, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "legacy", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil || legacy.Status != rowActive {
		t.Fatalf("setup: %+v %v", legacy, err)
	}
	container, err := pg.ProjectForDatabase(context.Background(), legacy.ProjectID)
	if err != nil {
		t.Fatalf("container of the legacy project: %v", err)
	}

	second := addToContainer(t, svc, container.ID)

	legacyRow, _ := pg.FindByProjectID(legacy.ProjectID)
	if second.Namespace == legacyRow.Namespace || !mock.Namespaces[legacyRow.Namespace] {
		t.Fatalf("second in %s, legacy in %s", second.Namespace, legacyRow.Namespace)
	}
	stored, _ := pg.FindProject(context.Background(), container.ID)
	if stored.Namespace != legacyRow.Namespace {
		t.Fatalf("the project's namespace became %s, want its first database's %s", stored.Namespace, legacyRow.Namespace)
	}
	mock.Calls = nil
	delete(mock.Namespaces, legacyRow.Namespace)
	if err := recreateNamespace(svc, legacyRow); err != nil {
		t.Fatalf("recreate: %v", err)
	}
	if !slices.Equal(namespaceCalls(mock, "Create"), []string{"CreateProjectNamespace:" + legacyRow.Namespace}) {
		t.Fatalf("calls %v, want the project namespace", mock.Calls)
	}
}

func requireLegacyUnchanged(t *testing.T, pg *postgres.Store, mock *k8s.MockClient, legacy *domain.ProvisioningResponse, container *domain.Project, when string) {
	t.Helper()
	row, _ := pg.FindByProjectID(legacy.ProjectID)
	if row == nil || row.Status != rowActive || row.Namespace != legacy.Namespace || !mock.Namespaces[legacy.Namespace] {
		t.Fatalf("%s: legacy row %+v, want it ACTIVE in its namespace", when, row)
	}
	stored, err := pg.FindProject(context.Background(), container.ID)
	if err != nil || stored.Status != domain.ProjectActive || stored.Namespace != container.Namespace || stored.Name != container.Name {
		t.Fatalf("%s: container %+v %v, want it as it was (%+v)", when, stored, err, container)
	}
}

func TestFailedSecondDatabaseOfALegacyProjectRemovesOnlyItsNamespace(t *testing.T) {
	pg := pgstore.New(t)
	svc, mock := containerServiceOn(t, pg, features.MultiDatabase)
	legacy, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "legacy", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil || legacy.Status != rowActive {
		t.Fatalf("setup: %+v %v", legacy, err)
	}
	container, err := pg.ProjectForDatabase(context.Background(), legacy.ProjectID)
	if err != nil {
		t.Fatalf("container of the legacy project: %v", err)
	}
	legacyUnchanged := func(when string) {
		t.Helper()
		requireLegacyUnchanged(t, pg, mock, legacy, container, when)
	}
	mock.CRDError = errors.New("cluster rejected")

	failed, err := svc.AddContainerDatabase(context.Background(), container.ID, testUser1, addRequestFor(svc, container.ID))

	mock.CRDError = nil
	if err != nil || failed.Status != rowFailed {
		t.Fatalf("add: %+v %v, want a FAILED second database", failed, err)
	}
	own := "DeleteNamespace:org1-" + failed.ProjectID
	if deleted := namespaceCalls(mock, "DeleteNamespace:"); !slices.Equal(deleted, []string{own}) {
		t.Fatalf("deleted %v, want only %s", deleted, own)
	}
	legacyUnchanged("after the failed add")

	unprotect(t, pg, failed.ProjectID)
	if err := svc.Deprovision(context.Background(), failed.ProjectID); err != nil {
		t.Fatalf("delete the failed database: %v", err)
	}
	if deleted := slices.Compact(namespaceCalls(mock, "DeleteNamespace:")); !slices.Equal(deleted, []string{own}) {
		t.Fatalf("deleting the failed database deleted %v, want only %s", deleted, own)
	}
	if row, _ := pg.FindByProjectID(failed.ProjectID); row != nil {
		t.Fatalf("failed row %+v survived its delete", row)
	}
	legacyUnchanged("after deleting the failed database")
}

func TestTheFirstDatabaseOfALegacyProjectGoesLast(t *testing.T) {
	pg := pgstore.New(t)
	svc, mock := containerServiceOn(t, pg, features.MultiDatabase)
	legacy, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "legacy", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil || legacy.Status != rowActive {
		t.Fatalf("setup: %+v %v", legacy, err)
	}
	container, _ := pg.ProjectForDatabase(context.Background(), legacy.ProjectID)
	second := addToContainer(t, svc, container.ID)
	unprotect(t, pg, legacy.ProjectID)
	unprotect(t, pg, second.ProjectID)

	if err := svc.Deprovision(context.Background(), legacy.ProjectID); !errors.Is(err, ErrDatabaseHoldsProjectApps) {
		t.Fatalf("delete the first database: got %v, want ErrDatabaseHoldsProjectApps", err)
	}
	if !mock.Namespaces[legacy.Namespace] || len(namespaceCalls(mock, "DeleteNamespace:")) != 0 {
		t.Fatal("a refused delete removed a namespace")
	}

	if err := svc.Deprovision(context.Background(), second.ProjectID); err != nil {
		t.Fatalf("delete the second database: %v", err)
	}
	if err := svc.Deprovision(context.Background(), legacy.ProjectID); err != nil {
		t.Fatalf("delete the first database once it is alone: %v", err)
	}
	if len(mock.Namespaces) != 0 {
		t.Fatalf("namespaces left: %v", mock.Namespaces)
	}
	if _, err := pg.FindProject(context.Background(), container.ID); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("the legacy container outlived its last database: %v", err)
	}
}

func TestDeleteContainerRemovesEveryNamespace(t *testing.T) {
	pg := pgstore.New(t)
	svc, mock := containerServiceOn(t, pg, features.MultiDatabase)
	container := pgContainer(t, pg, "org1")
	deleteEmpty := func() error {
		return pg.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
			return w.DeleteEmptyProject(context.Background(), container.ID, storage.KeepBackups)
		})
	}
	ids := []string{addToContainer(t, svc, container.ID).ProjectID, addToContainer(t, svc, container.ID).ProjectID}

	if err := deleteEmpty(); !errors.Is(err, storage.ErrContainerNotEmpty) {
		t.Fatalf("a project holding databases was deleted: %v", err)
	}
	for _, id := range ids {
		unprotect(t, pg, id)
		if err := svc.Deprovision(context.Background(), id); err != nil {
			t.Fatalf("delete %s: %v", id, err)
		}
	}
	if len(mock.Namespaces) != 0 {
		t.Fatalf("namespaces left after every database was deleted: %v", mock.Namespaces)
	}
	if err := deleteEmpty(); err != nil {
		t.Fatalf("delete the emptied project: %v", err)
	}
}

// addingPauser is the stop a scheduled deletion waits for. A database is added to the project while it
// runs: before the pause is recorded, or after.
type addingPauser struct {
	pg          *postgres.Store
	add         func() error
	beforePause bool
	addErr      error
}

func (p *addingPauser) PauseForDeletion(ctx context.Context, projectID string, stopApps func(context.Context) error) error {
	if p.beforePause {
		p.addErr = p.add()
	}
	row, err := p.pg.FindByProjectID(projectID)
	if err != nil {
		return err
	}
	row.Status, row.PauseReason = string(domain.StatusPausing), PauseReasonDeletion
	if err := p.pg.Update(row); err != nil {
		return err
	}
	if err := stopApps(ctx); err != nil {
		return err
	}
	if !p.beforePause {
		p.addErr = p.add()
	}
	row.Status = string(domain.StatusPaused)
	return p.pg.Update(row)
}

func (*addingPauser) StopOpenUpgrade(context.Context, *domain.DatabaseInstance) error { return nil }

func legacyBeingScheduled(t *testing.T, beforePause bool) (*ProvisioningService, *postgres.Store, *addingPauser, *domain.ProvisioningResponse, *domain.Project) {
	t.Helper()
	pg := pgstore.New(t)
	svc, _ := containerServiceOn(t, pg, features.MultiDatabase)
	legacy, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "legacy", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil || legacy.Status != rowActive {
		t.Fatalf("setup: %+v %v", legacy, err)
	}
	unprotect(t, pg, legacy.ProjectID)
	container, err := pg.ProjectForDatabase(context.Background(), legacy.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	pauser := &addingPauser{pg: pg, beforePause: beforePause}
	pauser.add = func() error {
		_, err := svc.AddContainerDatabase(context.Background(), container.ID, testUser1, addRequestFor(svc, container.ID))
		return err
	}
	svc.SetDeletionPauser(pauser)
	return svc, pg, pauser, legacy, container
}

func TestADatabaseAddedWhileTheFirstStopsForDeletionIsRefused(t *testing.T) {
	svc, pg, pauser, legacy, container := legacyBeingScheduled(t, false)

	scheduled, err := svc.ScheduleDeletion(context.Background(), legacy.ProjectID, DeprovisionOptions{})

	if !errors.Is(pauser.addErr, storage.ErrProjectDeleting) {
		t.Fatalf("the add during the stop: got %v, want it refused", pauser.addErr)
	}
	if err != nil || scheduled.Status != string(domain.StatusPendingDeletion) {
		t.Fatalf("schedule: %+v %v, want the project scheduled", scheduled, err)
	}
	if held, _ := pg.DatabasesInProject(context.Background(), container.ID); held != 1 {
		t.Fatalf("the project holds %d databases, want only the one being deleted", held)
	}
}

func TestADatabaseAddedJustBeforeTheStopKeepsTheFirstFromBeingScheduled(t *testing.T) {
	svc, pg, pauser, legacy, container := legacyBeingScheduled(t, true)

	_, err := svc.ScheduleDeletion(context.Background(), legacy.ProjectID, DeprovisionOptions{})

	if pauser.addErr != nil {
		t.Fatalf("the add before the stop: %v", pauser.addErr)
	}
	if !errors.Is(err, ErrDatabaseHoldsProjectApps) {
		t.Fatalf("schedule: got %v, want ErrDatabaseHoldsProjectApps", err)
	}
	row, _ := pg.FindByProjectID(legacy.ProjectID)
	if row.Status == string(domain.StatusPendingDeletion) || domain.IsDeletionStatus(row.Status) {
		t.Fatalf("the first database is %s although a sibling was added", row.Status)
	}
	if held, _ := pg.DatabasesInProject(context.Background(), container.ID); held != 2 {
		t.Fatalf("the project holds %d databases, want both", held)
	}
	if err := svc.Deprovision(context.Background(), legacy.ProjectID); !errors.Is(err, ErrDatabaseHoldsProjectApps) {
		t.Fatalf("the immediate delete: got %v, want ErrDatabaseHoldsProjectApps", err)
	}
}
