package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type builtDatabase struct {
	id      string
	ok      bool
	called  bool
	release func()
}

func (b *builtDatabase) record(_ context.Context, id string, ok bool, release func()) {
	b.id, b.ok, b.called, b.release = id, ok, true, release
}

func TestARestoringAddLeavesTheBuiltDatabaseRestoringNotActive(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	var build func()
	svc.SetBackgroundRunner(func(f func()) { build = f })
	built := &builtDatabase{}

	accepted, err := svc.AddRestoringDatabase(context.Background(), container, testUser1, addPostgres(), built.record)
	if err != nil {
		t.Fatal(err)
	}
	build()
	row, _ := store.FindByProjectID(accepted.ProjectID)
	if row == nil || row.Status != string(domain.StatusRestoring) || domain.IsActive(row.Status) {
		t.Fatalf("row %+v: a database waiting for its data is never ACTIVE", row)
	}
	if !built.called || !built.ok || built.id != accepted.ProjectID {
		t.Fatalf("built = %+v", built)
	}
}

// The control: the same add without the restore is ACTIVE, so the RESTORING above is the restore's doing.
func TestThePlainAddOfTheSameDatabaseIsActive(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	added := addToContainer(t, svc, container)
	if row, _ := store.FindByProjectID(added.ProjectID); row == nil || row.Status != "ACTIVE" {
		t.Fatalf("row %+v", row)
	}
}

func TestARestoringAddThatFailsToBuildIsToldAsAFailureAndLeavesNoDatabase(t *testing.T) {
	svc, store, mock, container := containerService(t, features.MultiDatabase)
	var build func()
	svc.SetBackgroundRunner(func(f func()) { build = f })
	built := &builtDatabase{}
	mock.CRDError = errors.New("cluster rejected")

	accepted, err := svc.AddRestoringDatabase(context.Background(), container, testUser1, addPostgres(), built.record)
	if err != nil {
		t.Fatal(err)
	}
	build()
	if !built.called || built.ok {
		t.Fatalf("built = %+v, want a failure", built)
	}
	if row, _ := store.FindByProjectID(accepted.ProjectID); row != nil {
		t.Fatalf("a failed build is cleared away: %+v", row)
	}
}

func TestARestoringAddIsRefusedWhereAnAddIsRefused(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	svc.SetOrgGuard(orgguard.New(store, func(context.Context) (map[string]bool, error) { return map[string]bool{"org1": true}, nil }))
	built := &builtDatabase{}
	if _, err := svc.AddRestoringDatabase(context.Background(), container, testUser1, addPostgres(), built.record); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("got %v, want ErrOrgSuspended", err)
	}
	if built.called {
		t.Fatal("a refused add builds nothing")
	}
}

func TestARestoringAddNamesTheDatabaseOnlyWhenTheContainerHoldsAnother(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	svc.SetBackgroundRunner(func(f func()) { f() })
	req := addPostgres()
	req.ProjectName = "restored"
	first, err := svc.AddRestoringDatabase(context.Background(), container, testUser1, req, (&builtDatabase{}).record)
	if err != nil {
		t.Fatalf("an empty container takes the first database under the name asked: %v", err)
	}
	if row, _ := store.FindByProjectID(first.ProjectID); row == nil || row.ProjectName == "" {
		t.Fatalf("row %+v", row)
	}
}

func TestARestoringAddIntoAStubIsRefusedAndTheStubSurvives(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	stub := createWithoutDatabase(t, svc)
	stubRow, _ := store.FindByProjectID(stub.ProjectID)
	err := svc.containers.(linkedContainers).Projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.InsertDatabase(context.Background(), stubRow, container)
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetBackgroundRunner(func(f func()) { f() })
	built := &builtDatabase{}

	_, err = svc.AddRestoringDatabase(context.Background(), container, testUser1, addPostgres(), built.record)
	if !errors.Is(err, ErrHeldRestoreIntoStub) {
		t.Fatalf("got %v, want ErrHeldRestoreIntoStub", err)
	}
	if built.called {
		t.Fatal("a refused restore builds nothing, so nothing can later be removed as its own")
	}
	if row, _ := store.FindByProjectID(stub.ProjectID); row == nil || !row.NoDatabase || row.Status != string(domain.StatusActive) {
		t.Fatalf("the project's own row must be left as it was: %+v", row)
	}
}

// The control: a container that holds a real database takes the restore, so the refusal above is about the stub alone.
func TestARestoringAddIntoAContainerWithADatabaseIsNotRefusedAsAStub(t *testing.T) {
	svc, _, _, container := containerService(t, features.MultiDatabase)
	addToContainer(t, svc, container)
	svc.SetBackgroundRunner(func(f func()) { f() })
	req := addPostgres()
	req.ProjectName = "restored"
	if _, err := svc.AddRestoringDatabase(context.Background(), container, testUser1, req, (&builtDatabase{}).record); errors.Is(err, ErrHeldRestoreIntoStub) {
		t.Fatalf("a container with a database is not a stub: %v", err)
	}
}

// refusingBudget is a container store whose plan budget refuses the new database, as the store does under the org lock.
type refusingBudget struct {
	linkedContainers
	refusal *planbudget.Refusal
}

func (r refusingBudget) WithV2Writer(ctx context.Context, fn func(storage.ProjectWriter) error) error {
	return r.linkedContainers.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return fn(budgetWriter{w, r.refusal}) })
}

type budgetWriter struct {
	storage.ProjectWriter
	refusal *planbudget.Refusal
}

func (b budgetWriter) InsertContainerDatabase(context.Context, *domain.DatabaseInstance, string, bool) (string, error) {
	return "", b.refusal
}

// A restore is a new database: out of credit or over the plan it is refused with the plan's own words, and builds nothing.
func TestARestoringAddCountsAgainstThePlanAndTheCreditLikeAnyAdd(t *testing.T) {
	for name, refusal := range map[string]*planbudget.Refusal{
		"credit used up": {Dimension: "CPU", CreditExhausted: true},
		"plan is full":   {Dimension: "MEMORY"},
	} {
		t.Run(name, func(t *testing.T) {
			svc, store, mock, container := containerService(t, features.MultiDatabase)
			svc.SetContainerStore(refusingBudget{svc.containers.(linkedContainers), refusal})
			built := &builtDatabase{}
			_, err := svc.AddRestoringDatabase(context.Background(), container, testUser1, addPostgres(), built.record)
			var got *planbudget.Refusal
			if !errors.As(err, &got) || got.CreditExhausted != refusal.CreditExhausted {
				t.Fatalf("got %v, want the plan's refusal", err)
			}
			if rows, _ := store.FindAll(); len(rows) != 0 || len(mock.CRDs) != 0 || built.called {
				t.Fatalf("a refused restore built something: rows %d crds %d", len(rows), len(mock.CRDs))
			}
		})
	}
}

func restoringDatabase(t *testing.T, svc *ProvisioningService, container string) string {
	t.Helper()
	var build func()
	svc.SetBackgroundRunner(func(f func()) { build = f })
	built := &builtDatabase{}
	accepted, err := svc.AddRestoringDatabase(context.Background(), container, testUser1, namedPostgres("restored"), built.record)
	if err != nil {
		t.Fatal(err)
	}
	build()
	built.release()
	return accepted.ProjectID
}

func TestSettlingARestoredDatabaseMakesItActiveOnceAndOnlyWhileItIsRestoring(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	first := addToContainer(t, svc, container)
	restored := restoringDatabase(t, svc, container)

	if err := svc.SettleRestoredDatabase(restored); err != nil {
		t.Fatal(err)
	}
	if row, _ := store.FindByProjectID(restored); row == nil || row.Status != "ACTIVE" {
		t.Fatalf("row %+v", row)
	}
	// The control: a database that is not RESTORING is never touched by a settle, whatever its id.
	if err := svc.SettleRestoredDatabase(first.ProjectID); !errors.Is(err, storage.ErrProjectNotRestoring) {
		t.Fatalf("settling an active database: %v", err)
	}
	if err := svc.SettleRestoredDatabase("nosuch"); !errors.Is(err, storage.ErrProjectNotRestoring) {
		t.Fatalf("settling an unknown database: %v", err)
	}
}

func TestARestoredDatabaseThatIsBeingDeletedIsNotMadeActive(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	addToContainer(t, svc, container)
	restored := restoringDatabase(t, svc, container)
	row, _ := store.FindByProjectID(restored)
	row.Status = string(domain.StatusDeleting)
	if err := store.Update(row); err != nil {
		t.Fatal(err)
	}
	if err := svc.SettleRestoredDatabase(restored); !errors.Is(err, storage.ErrProjectNotRestoring) {
		t.Fatalf("got %v", err)
	}
}

func TestRemovingAFailedRestoredDatabaseRemovesOnlyItAndTellsTheProject(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	first := addToContainer(t, svc, container)
	restored := restoringDatabase(t, svc, container)

	if err := svc.RemoveFailedRestoredDatabase(context.Background(), container, restored, "the held backup could not be loaded"); err != nil {
		t.Fatal(err)
	}
	if row, _ := store.FindByProjectID(restored); row != nil {
		t.Fatalf("the failed copy is still there: %+v", row)
	}
	if row, _ := store.FindByProjectID(first.ProjectID); row == nil || row.Status != "ACTIVE" {
		t.Fatalf("the project's own database was touched: %+v", row)
	}
	if kept, _ := svc.containers.FindProject(context.Background(), container); kept == nil || !strings.Contains(kept.AddFailureReason, "could not be loaded") {
		t.Fatalf("container %+v, want the reason on it", kept)
	}
}

func restoringRowOf(t *testing.T, store *storage.FileSystemStore, id string) *domain.DatabaseInstance {
	t.Helper()
	row, err := store.FindByProjectID(id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestARecoveryPassRemovesAHeldRestoreNobodyIsLoadingAndOnlyThat(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	kept := addToContainer(t, svc, container)
	svc.SetBackgroundRunner(func(f func()) { f() })
	built := &builtDatabase{}
	req := addPostgres()
	req.ProjectName = "restored"
	accepted, err := svc.AddRestoringDatabase(context.Background(), container, testUser1, req, built.record)
	if err != nil || !built.ok {
		t.Fatalf("restoring add: %v %+v", err, built)
	}
	if row := restoringRowOf(t, store, accepted.ProjectID); row == nil || row.CurrentStep != domain.RestoreStepLoadingHeldBackup {
		t.Fatalf("the load is filed on the row: %+v", row)
	}

	if got := svc.RecoverInterruptedHeldRestores(context.Background()); len(got) != 0 {
		t.Fatalf("a load that holds its lease is alive and is left alone, removed %v", got)
	}
	built.release()
	row := restoringRowOf(t, store, accepted.ProjectID)
	row.CurrentStep = domain.RestoreStepRestoring
	if err := store.Update(row); err != nil {
		t.Fatal(err)
	}
	if got := svc.RecoverInterruptedHeldRestores(context.Background()); len(got) != 0 || restoringRowOf(t, store, accepted.ProjectID) == nil {
		t.Fatalf("a restore of another kind (%s) is not this pass's to remove, removed %v", row.CurrentStep, got)
	}
	row.CurrentStep = domain.RestoreStepLoadingHeldBackup
	if err := store.Update(row); err != nil {
		t.Fatal(err)
	}

	got := svc.RecoverInterruptedHeldRestores(context.Background())
	if len(got) != 1 || got[0] != accepted.ProjectID || restoringRowOf(t, store, accepted.ProjectID) != nil {
		t.Fatalf("the database nobody is loading is removed: %v", got)
	}
	if restoringRowOf(t, store, kept.ProjectID) == nil {
		t.Fatal("a database the restore did not create is never removed")
	}
}
