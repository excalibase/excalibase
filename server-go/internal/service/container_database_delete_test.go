package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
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
	for _, status := range []domain.ProvisioningStage{domain.StatusDeleting, domain.StatusBackupsPendingDelete} {
		row.Status = string(status)
		if err := svc.refuseAppsNamespaceWithSiblings(context.Background(), row); err != nil {
			t.Fatalf("a row already %s was refused: %v", status, err)
		}
	}
}

func TestADeleteIsRefusedWhileAStoreThatHoldsContainersIsNotWired(t *testing.T) {
	svc, store, mock := setupProvisioningTest(t)
	legacy, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "legacy", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	unprotect(t, store, legacy.ProjectID)
	svc.store = containerHoldingStore{InstanceStore: store, ProjectReader: fakestore.NewProjects()}
	mock.Calls = nil

	row, _ := store.FindByProjectID(legacy.ProjectID)
	if err := svc.refuseAppsNamespaceWithSiblings(context.Background(), row); !errors.Is(err, errContainersNotWired) {
		t.Fatalf("got %v, want the delete refused while the containers cannot be read", err)
	}
	if err := svc.Deprovision(context.Background(), legacy.ProjectID); err == nil {
		t.Fatal("the delete went ahead")
	}
	if row, _ := store.FindByProjectID(legacy.ProjectID); row == nil || row.Status != rowActive || len(namespaceCalls(mock, "DeleteNamespace:")) != 0 {
		t.Fatalf("row %+v, calls %v: a refused delete touched the project", row, mock.Calls)
	}
}

// schedule marks the row scheduled for deletion and already due, as the grace period's end finds it.
func schedule(t *testing.T, svc *ProvisioningService, store storage.InstanceStore, id string) {
	t.Helper()
	row, _ := store.FindByProjectID(id)
	due := svc.deletionClock().Add(-time.Minute)
	row.Status, row.DeletionDueAt, row.DeletionScheduledAt = string(domain.StatusPendingDeletion), &due, &due
	if err := store.Update(row); err != nil {
		t.Fatalf("schedule %s: %v", id, err)
	}
}

func TestTheFirstDatabaseIsScheduledOnceEverySiblingIsGoing(t *testing.T) {
	svc, store, _, legacy, second := legacyWithSecond(t)
	row, _ := store.FindByProjectID(legacy)
	if err := svc.refuseAppsNamespaceWithSiblings(context.Background(), row); !errors.Is(err, ErrDatabaseHoldsProjectApps) {
		t.Fatalf("a live sibling: got %v, want ErrDatabaseHoldsProjectApps", err)
	}

	schedule(t, svc, store, second)

	if err := svc.refuseAppsNamespaceWithSiblings(context.Background(), row); err != nil {
		t.Fatalf("every sibling is scheduled: %v", err)
	}
	if _, err := store.BeginDeletion(second, nil); err != nil {
		t.Fatalf("start the sibling's teardown: %v", err)
	}
	if err := svc.refuseAppsNamespaceWithSiblings(context.Background(), row); err != nil {
		t.Fatalf("every sibling is being deleted: %v", err)
	}
}

func TestOneDueSweepDeletesAProjectsDatabasesSiblingsFirst(t *testing.T) {
	svc, store, mock, legacy, second := legacyWithSecond(t)
	schedule(t, svc, store, second)
	schedule(t, svc, store, legacy)

	report := svc.RunDueDeletions(context.Background())

	if !slices.Equal(report.Deleted, []string{second, legacy}) || len(report.Failed) != 0 {
		t.Fatalf("report %+v, want the sibling then the project's own database, in one pass", report)
	}
	if len(mock.Namespaces) != 0 {
		t.Fatalf("namespaces left: %v", mock.Namespaces)
	}
}

func TestTheDueSweepLeavesTheFirstDatabaseScheduledWhenASiblingWasCancelled(t *testing.T) {
	svc, store, mock, legacy, second := legacyWithSecond(t)
	schedule(t, svc, store, second)
	schedule(t, svc, store, legacy)
	cancelled, _ := store.FindByProjectID(second)
	cancelled.Status, cancelled.DeletionDueAt, cancelled.DeletionScheduledAt = string(domain.StatusPaused), nil, nil
	if err := store.Update(cancelled); err != nil {
		t.Fatalf("cancel the sibling: %v", err)
	}

	report := svc.RunDueDeletions(context.Background())

	if len(report.Deleted) != 0 || len(report.Failed) != 0 {
		t.Fatalf("report %+v, want the first database left waiting, not failed", report)
	}
	row, _ := store.FindByProjectID(legacy)
	if row == nil || row.Status != string(domain.StatusPendingDeletion) || len(namespaceCalls(mock, "DeleteNamespace:")) != 0 {
		t.Fatalf("row %+v, deletes %v: want it still scheduled and untouched", row, namespaceCalls(mock, "DeleteNamespace:"))
	}
	if row.DeletionHeldBy != second {
		t.Fatalf("deletionHeldBy %q, want the cancelled sibling %q on the row", row.DeletionHeldBy, second)
	}
}

// The age of a row is the server's clock: the project's own database goes last whatever it says.
func TestOneDueSweepDeletesTheSiblingFirstWhateverTheAges(t *testing.T) {
	svc, store, _, legacy, second := legacyWithSecond(t)
	row, _ := store.FindByProjectID(legacy)
	later := domain.FlexTime{Time: svc.deletionClock().Add(time.Hour)}
	row.CreatedAt = &later
	if err := store.Update(row); err != nil {
		t.Fatal(err)
	}
	schedule(t, svc, store, second)
	schedule(t, svc, store, legacy)

	report := svc.RunDueDeletions(context.Background())

	if !slices.Equal(report.Deleted, []string{second, legacy}) || len(report.Failed) != 0 {
		t.Fatalf("report %+v, want the sibling then the project's own database, in one pass", report)
	}
}

func TestACancelledDeletionClearsTheHoldAndThePauseItStartedWith(t *testing.T) {
	svc, store, _ := setupProvisioningTest(t)
	made, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "only", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	legacy := made.ProjectID
	schedule(t, svc, store, legacy)
	row, _ := store.FindByProjectID(legacy)
	row.Status, row.PauseReason, row.DeletionHeldBy = string(domain.StatusPendingDeletion), PauseReasonDeletion, "proj-held"
	if err := store.Update(row); err != nil {
		t.Fatal(err)
	}

	if err := svc.CancelDeletion(context.Background(), legacy); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	row, _ = store.FindByProjectID(legacy)
	if row.Status == string(domain.StatusPendingDeletion) || row.PauseReason != "" || row.DeletionHeldBy != "" {
		t.Fatalf("row %s pauseReason %q deletionHeldBy %q, want the deletion's marks gone", row.Status, row.PauseReason, row.DeletionHeldBy)
	}
}

func TestTheRefusalOfThePauseForDeletionReachesTheCallerAsItIs(t *testing.T) {
	held := &storage.AppsNamespaceHeldError{ProjectID: "proj-first", HeldBy: "proj-second"}

	err := deletionStopError(fmt.Errorf("persist PAUSING state for proj-first: %w", held))

	if !errors.Is(err, ErrDatabaseHoldsProjectApps) || err.Error() != held.Error() {
		t.Fatalf("got %q, want %q", err, held)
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

// containersReadableExcept reads every container but the one of a single database.
type containersReadableExcept struct {
	storage.ProjectWriteStore
	unreadable string
}

func (c containersReadableExcept) ProjectForDatabase(_ context.Context, databaseID string) (*domain.Project, error) {
	if databaseID == c.unreadable {
		return nil, errors.New("platform database is down")
	}
	return &domain.Project{ID: "prj-shop", Namespace: "org1-prj-shop"}, nil
}

// A database whose container cannot be read may be the one the project's apps share: it goes last, and the
// delete guard decides.
func TestADatabaseWhoseContainerCannotBeReadIsOrderedLast(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	svc.SetContainerStore(containersReadableExcept{unreadable: "unread"})
	older := &domain.DatabaseInstance{ProjectID: "older", Namespace: "org1-older", CreatedAt: &domain.FlexTime{Time: time.Unix(1, 0)}}
	unread := &domain.DatabaseInstance{ProjectID: "unread", Namespace: "org1-unread", CreatedAt: &domain.FlexTime{Time: time.Unix(2, 0)}}

	got := svc.DeletionOrder(context.Background(), []*domain.DatabaseInstance{older, unread})

	if len(got) != 2 || got[0] != older || got[1] != unread {
		t.Fatalf("order %s, %s: want the unread one last", got[0].ProjectID, got[1].ProjectID)
	}
}

// EXC-946: Studio says whether it told the user this is the project's last database. A delete that finds
// otherwise is refused, so a stale page never deletes a project it described as staying.
func TestADeleteTellingItIsNotTheLastDatabaseIsRefusedWhenNoSiblingStays(t *testing.T) {
	svc, store, _, legacy, second := legacyWithSecond(t)
	secondRow, _ := store.FindByProjectID(second)
	secondRow.Status = string(domain.StatusDeleting)
	if err := store.Update(secondRow); err != nil {
		t.Fatal(err)
	}

	_, err := svc.ScheduleDeletion(context.Background(), legacy, DeprovisionOptions{ExpectLastDatabase: boolRef(false)})
	if !errors.Is(err, ErrDatabasesChanged) {
		t.Fatalf("a sibling already being deleted does not stay: got %v, want ErrDatabasesChanged", err)
	}
	if row, _ := store.FindByProjectID(legacy); row.Status != rowActive {
		t.Fatalf("a refused delete moved the row to %s", row.Status)
	}
}

func TestADeleteTellingItIsTheLastDatabaseIsRefusedWhileASiblingStays(t *testing.T) {
	svc, store, _, _, second := legacyWithSecond(t)

	_, err := svc.ScheduleDeletion(context.Background(), second, DeprovisionOptions{ExpectLastDatabase: boolRef(true)})
	if !errors.Is(err, ErrDatabasesChanged) {
		t.Fatalf("got %v, want ErrDatabasesChanged", err)
	}
	if row, _ := store.FindByProjectID(second); row.Status != rowActive {
		t.Fatalf("a refused delete moved the row to %s", row.Status)
	}
}

func TestADeleteThatSaysNothingOfTheLastDatabaseIsAsItWas(t *testing.T) {
	svc, _, _, _, second := legacyWithSecond(t)
	if _, err := svc.ScheduleDeletion(context.Background(), second, DeprovisionOptions{}); err != nil && errors.Is(err, ErrDatabasesChanged) {
		t.Fatalf("no expectation was given: %v", err)
	}
}

func TestADeleteWithTheRightExpectationGoes(t *testing.T) {
	svc, _, _, _, second := legacyWithSecond(t)
	if _, err := svc.ScheduleDeletion(context.Background(), second, DeprovisionOptions{ExpectLastDatabase: boolRef(false)}); errors.Is(err, ErrDatabasesChanged) {
		t.Fatalf("a sibling stays and the page said so: %v", err)
	}
}

// The expectation is checked at admission, before anything stops. After the stop a refusal would leave the
// database paused with nothing scheduled, so scheduling never re-checks it.
func TestSchedulingAfterTheStopDoesNotRefuseOnTheExpectation(t *testing.T) {
	svc, store, _, _, second := legacyWithSecond(t)
	row, _ := store.FindByProjectID(second)
	row.Status, row.PauseReason = string(domain.StatusPaused), PauseReasonDeletion
	if err := store.Update(row); err != nil {
		t.Fatal(err)
	}
	stopped, err := svc.markPendingDeletion(context.Background(), second, DeprovisionOptions{ExpectLastDatabase: boolRef(true)})
	if err != nil {
		t.Fatalf("scheduling after the stop: %v", err)
	}
	if row, _ := store.FindByProjectID(second); row.Status != string(domain.StatusPendingDeletion) || stopped == nil {
		t.Fatalf("row is %s, want it scheduled", row.Status)
	}
}

// A due deletion refused because apps or sites are filed under the database shows the sibling that stays as the reason.
func TestADueDeletionHeldByAppsShowsTheSiblingAsTheReason(t *testing.T) {
	svc, store, _, legacy, second := legacyWithSecond(t)
	schedule(t, svc, store, second)

	svc.recordDeletionHold(second, &storage.DatabaseHoldsAppsError{ProjectID: second, HeldBy: legacy})

	if row, _ := store.FindByProjectID(second); row.DeletionHeldBy != legacy {
		t.Fatalf("deletionHeldBy %q, want %q", row.DeletionHeldBy, legacy)
	}
}
