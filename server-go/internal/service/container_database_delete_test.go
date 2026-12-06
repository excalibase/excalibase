package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-946: the database whose namespace is the project's own shares it with the project's apps. While the
// project holds another database it is not deleted, because its delete removes that namespace.

// legacyWithSecond is a project made the old way that then got a second database.
func legacyWithSecond(t *testing.T) (*ProvisioningService, *storage.FileSystemStore, *k8s.MockClient, string, string) {
	t.Helper()
	svc, store, mock, _ := containerService(t, features.MultiDatabase)
	legacy, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "legacy", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	row, _ := store.FindByProjectID(legacy.ProjectID)
	container := linkLegacy(t, svc.containers.(linkedContainers), row)
	second := addToContainer(t, svc, container)
	unprotect(t, store, legacy.ProjectID)
	unprotect(t, store, second.ProjectID)
	mock.Calls = nil
	return svc, store, mock, legacy.ProjectID, second.ProjectID
}

func TestDeletingTheAppsNamespaceDatabaseIsRefusedWhileTheProjectHoldsAnother(t *testing.T) {
	svc, store, mock, legacy, _ := legacyWithSecond(t)

	if err := svc.Deprovision(context.Background(), legacy); !errors.Is(err, ErrDatabaseHoldsProjectApps) {
		t.Fatalf("delete: got %v, want ErrDatabaseHoldsProjectApps", err)
	}
	if _, err := svc.ScheduleDeletion(context.Background(), legacy, DeprovisionOptions{}); !errors.Is(err, ErrDatabaseHoldsProjectApps) {
		t.Fatalf("schedule: got %v, want ErrDatabaseHoldsProjectApps", err)
	}
	row, _ := store.FindByProjectID(legacy)
	if row == nil || row.Status != rowActive || len(namespaceCalls(mock, "DeleteNamespace:")) != 0 {
		t.Fatalf("row %+v, deletes %v: a refused delete touched the project", row, namespaceCalls(mock, "DeleteNamespace:"))
	}
}

func TestDeletingADatabaseInItsOwnNamespaceIsNotHeldByItsSiblings(t *testing.T) {
	svc, store, mock, legacy, second := legacyWithSecond(t)
	secondRow, _ := store.FindByProjectID(second)
	legacyRow, _ := store.FindByProjectID(legacy)

	if err := svc.Deprovision(context.Background(), second); err != nil {
		t.Fatalf("delete the second database: %v", err)
	}
	if mock.Namespaces[secondRow.Namespace] || !mock.Namespaces[legacyRow.Namespace] {
		t.Fatalf("namespaces %v, want only the second database's gone", mock.Namespaces)
	}
}

func TestATeardownAlreadyUnderWayIsNotStrandedByASibling(t *testing.T) {
	svc, store, _, legacy, _ := legacyWithSecond(t)
	row, _ := store.FindByProjectID(legacy)
	for _, status := range []domain.ProvisioningStage{domain.StatusDeleting, domain.StatusBackupsPendingDelete, domain.StatusPendingDeletion} {
		row.Status = string(status)
		if err := svc.refuseAppsNamespaceWithSiblings(context.Background(), row); err != nil {
			t.Fatalf("a row already %s was refused: %v", status, err)
		}
	}
}

func TestADeleteIsRefusedWhenTheContainerCannotBeRead(t *testing.T) {
	svc, store, mock, legacy, second := legacyWithSecond(t)
	svc.SetContainerStore(unreadableContainers{svc.containers})

	for _, id := range []string{legacy, second} {
		if err := svc.Deprovision(context.Background(), id); err == nil || errors.Is(err, ErrDatabaseHoldsProjectApps) {
			t.Fatalf("%s: got %v, want the unread container to fail the delete", id, err)
		}
		if row, _ := store.FindByProjectID(id); row == nil || row.Status != rowActive {
			t.Fatalf("%s: row %+v, want it untouched", id, row)
		}
	}
	if len(namespaceCalls(mock, "DeleteNamespace:")) != 0 {
		t.Fatalf("deletes %v", mock.Calls)
	}
}

func TestAProjectWithOneDatabaseIsDeletedAsBefore(t *testing.T) {
	svc, store, mock, _ := containerService(t, features.MultiDatabase)
	legacy, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "legacy", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	row, _ := store.FindByProjectID(legacy.ProjectID)
	linkLegacy(t, svc.containers.(linkedContainers), row)
	unprotect(t, store, legacy.ProjectID)

	if err := svc.Deprovision(context.Background(), legacy.ProjectID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if mock.Namespaces[row.Namespace] {
		t.Fatal("the project's namespace survived its delete")
	}
}
