//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A Free database holds 0.5 vCPU, so a gate of 1000 holds two of them.

func seedContainer(t *testing.T, store *Store, org string) string {
	t.Helper()
	project := &domain.Project{OrgID: org, OwnerID: "user-" + org, Name: "Shop", Namespace: org + "-shop", Status: domain.ProjectActive}
	err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.CreateProject(context.Background(), project)
	})
	if err != nil {
		t.Fatalf("seed container: %v", err)
	}
	return project.ID
}

func addMore(store *Store, container string, inst *domain.DatabaseInstance) error {
	return store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		_, err := w.InsertContainerDatabase(context.Background(), inst, container, true)
		return err
	})
}

func inNamespace(project, org, namespace string) *domain.DatabaseInstance {
	inst := instanceRow(project, org)
	inst.Namespace = namespace
	return inst
}

func TestSecondDatabaseWithinBudgetAdmitted(t *testing.T) {
	store, org := budgetOrg(t, 1000)
	container := seedContainer(t, store, org)
	if err := addMore(store, container, instanceRow("proj-m-one", org)); err != nil {
		t.Fatal(err)
	}
	if err := addMore(store, container, instanceRow("proj-m-two", org)); err != nil {
		t.Fatalf("a second 0.5 vCPU database on 1 vCPU: %v", err)
	}
}

func TestSecondDatabaseOverBudgetRefused(t *testing.T) {
	store, org := budgetOrg(t, 500)
	container := seedContainer(t, store, org)
	if err := addMore(store, container, instanceRow("proj-o-one", org)); err != nil {
		t.Fatal(err)
	}
	err := addMore(store, container, instanceRow("proj-o-two", org))
	var refusal *planbudget.Refusal
	if !errors.As(err, &refusal) || refusal.Dimension != "CPU" || refusal.Need.CPUMilli != freeDatabaseCPU || refusal.Left.CPUMilli != 0 || refusal.Budget.CPUMilli != 500 {
		t.Fatalf("a second database past the budget must be refused with the user's numbers: %v %+v", err, refusal)
	}
	if got, _ := store.FindByProjectID("proj-o-two"); got != nil {
		t.Fatal("a refused add must leave no row")
	}
}

// No count cap exists, so the smallest database is the floor: what is left is under it, the add is refused.
func TestSecondDatabaseBelowMinimumSizeRefused(t *testing.T) {
	store, org := budgetOrg(t, 700)
	container := seedContainer(t, store, org)
	if err := addMore(store, container, instanceRow("proj-s-one", org)); err != nil {
		t.Fatal(err)
	}
	err := addMore(store, container, instanceRow("proj-s-two", org))
	var refusal *planbudget.Refusal
	if !errors.As(err, &refusal) || refusal.Left.CPUMilli != 200 || refusal.Need.CPUMilli != freeDatabaseCPU {
		t.Fatalf("200 mCPU left, a 500 mCPU database: %v %+v", err, refusal)
	}
}

func TestPausedDatabaseReleasesBudgetForSecond(t *testing.T) {
	store, org := budgetOrg(t, 500)
	container := seedContainer(t, store, org)
	first := instanceRow("proj-p-one", org)
	first.Status = string(domain.StatusPaused)
	if err := addMore(store, container, first); err != nil {
		t.Fatal(err)
	}
	if err := addMore(store, container, instanceRow("proj-p-two", org)); err != nil {
		t.Fatalf("a paused database holds no CPU, so a second fits: %v", err)
	}
}

// The budget is the org's, whatever namespace a database lives in: spreading across namespaces buys nothing.
func TestBudgetEnforcedAcrossNamespaces(t *testing.T) {
	store, org := budgetOrg(t, 1000)
	container := seedContainer(t, store, org)
	for i := 1; i <= 2; i++ {
		inst := inNamespace(fmt.Sprintf("proj-n-%d", i), org, fmt.Sprintf("%s-ns-%d", org, i))
		if err := addMore(store, container, inst); err != nil {
			t.Fatalf("database %d: %v", i, err)
		}
	}
	err := addMore(store, container, inNamespace("proj-n-3", org, org+"-ns-3"))
	if !isRefusal(err) {
		t.Fatalf("a third database in a third namespace must be refused: %v", err)
	}
	other := seedContainer(t, store, org)
	if err := addMore(store, other, inNamespace("proj-n-4", org, org+"-ns-4")); !isRefusal(err) {
		t.Fatalf("a second container of the same org shares the budget: %v", err)
	}
}

func TestConcurrentSecondDatabasesRaceUnderOrgLock(t *testing.T) {
	store, org := budgetOrg(t, 1000)
	container := seedContainer(t, store, org)
	if err := addMore(store, container, instanceRow("proj-r-seed", org)); err != nil {
		t.Fatal(err)
	}
	steps := make([]func() error, 6)
	for i := range steps {
		project := fmt.Sprintf("proj-r-racer%d", i)
		steps[i] = func() error { return addMore(store, container, instanceRow(project, org)) }
	}
	exactlyOne(t, race(steps))
	if count, _ := store.DatabasesInProject(context.Background(), container); count != 2 {
		t.Fatalf("the container holds %d databases, want 2", count)
	}
}

func TestAddWithMoreNotAllowedLeavesTheBudgetUntouched(t *testing.T) {
	store, org := budgetOrg(t, 1000)
	container := seedContainer(t, store, org)
	if err := addMore(store, container, instanceRow("proj-z-one", org)); err != nil {
		t.Fatal(err)
	}
	err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		_, err := w.InsertContainerDatabase(context.Background(), instanceRow("proj-z-two", org), container, false)
		return err
	})
	if !errors.Is(err, storage.ErrProjectHasDatabase) {
		t.Fatalf("got %v", err)
	}
	if err := addMore(store, container, instanceRow("proj-z-three", org)); err != nil {
		t.Fatalf("the refused add must not have held budget: %v", err)
	}
}

func seedStub(t *testing.T, store *Store, container, project, org string) {
	t.Helper()
	stub := instanceRow(project, org)
	stub.NoDatabase = true
	err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.InsertDatabase(context.Background(), stub, container)
	})
	if err != nil {
		t.Fatalf("seed stub: %v", err)
	}
}

func fillOf(store *Store, container string, inst *domain.DatabaseInstance, more bool) (string, error) {
	var id string
	err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		var err error
		id, err = w.InsertContainerDatabase(context.Background(), inst, container, more)
		return err
	})
	return id, err
}

// F1: the second fill of a stub used to charge 0 and overwrite the reservation. A filled stub is a
// database: a second add is refused, and a larger one with more allowed is admitted as a new row, against the budget.
func TestFillingTheSameStubTwiceIsOneSuccess(t *testing.T) {
	store, org := budgetOrg(t, 500)
	container := seedContainer(t, store, org)
	seedStub(t, store, container, "proj-f-stub", org)
	if id, err := fillOf(store, container, instanceRow("proj-f-new", org), false); err != nil || id != "proj-f-stub" {
		t.Fatalf("first fill: %q %v", id, err)
	}
	if _, err := fillOf(store, container, instanceRow("proj-f-again", org), false); !errors.Is(err, storage.ErrProjectHasDatabase) {
		t.Fatalf("second fill: %v", err)
	}
}

func TestALargerSecondFillIsRefusedAndTheReservationStands(t *testing.T) {
	store, org := budgetOrg(t, 500)
	container := seedContainer(t, store, org)
	seedStub(t, store, container, "proj-g-stub", org)
	if _, err := fillOf(store, container, instanceRow("proj-g-new", org), false); err != nil {
		t.Fatal(err)
	}
	bigger := instanceRow("proj-g-big", org)
	bigger.Tier = domain.Standard
	if _, err := fillOf(store, container, bigger, true); !isRefusal(err) {
		t.Fatalf("a larger database past the budget must be refused: %v", err)
	}
	var cpu int64
	if err := store.db.QueryRow(`SELECT coalesce(sum(reserved_cpu_milli), 0) FROM database_instances WHERE org_id = $1`, org).Scan(&cpu); err != nil || cpu != freeDatabaseCPU {
		t.Fatalf("the org holds %d mCPU (%v), want the first fill's %d", cpu, err, freeDatabaseCPU)
	}
}

// The tier and kind come from the add; the namespace stays the stub's own, which apps and the interrupted-add
// recovery resolve from the row, and the add is told it so it builds there.
func TestAFilledStubCarriesTheTierOfTheAddAndKeepsItsOwnNamespace(t *testing.T) {
	store, org := budgetOrg(t, 20000)
	container := seedContainer(t, store, org)
	seedStub(t, store, container, "proj-h-stub", org)
	adding := inNamespace("proj-h-new", org, org+"-h-ns")
	adding.Tier = domain.Standard
	if _, err := fillOf(store, container, adding, false); err != nil {
		t.Fatal(err)
	}
	var tier, namespace, status, kind string
	if err := store.db.QueryRow(`SELECT tier, namespace, status, kind FROM database_instances WHERE project_id = 'proj-h-stub'`).Scan(&tier, &namespace, &status, &kind); err != nil {
		t.Fatal(err)
	}
	stubNamespace := org + "-proj-h-stub"
	if tier != string(domain.Standard) || namespace != stubNamespace || status != string(domain.StatusProvisioning) || kind != "PRIMARY" {
		t.Fatalf("the filled stub is %s %s %s %s", tier, namespace, status, kind)
	}
	if adding.Namespace != stubNamespace {
		t.Fatalf("the add was left to build in %q, not the stub's %q", adding.Namespace, stubNamespace)
	}
}

// A refilled stub starts clean: what an earlier failed add left on the row is gone, as the legacy move clears it.
func TestAFilledStubClearsWhatAnEarlierFailureLeft(t *testing.T) {
	store, org := budgetOrg(t, 20000)
	container := seedContainer(t, store, org)
	seedStub(t, store, container, "proj-k-stub", org)
	if _, err := store.db.Exec(`UPDATE database_instances SET failure_reason = 'boom', failure_stage = 'BUILDING', failure_step = 'cluster',
		rollback_log = 'rolled back', current_step = 'waiting' WHERE project_id = 'proj-k-stub'`); err != nil {
		t.Fatal(err)
	}
	if _, err := fillOf(store, container, instanceRow("proj-k-new", org), false); err != nil {
		t.Fatal(err)
	}
	var reason, stage, step, rollback, current string
	if err := store.db.QueryRow(`SELECT failure_reason, failure_stage, failure_step, rollback_log, current_step FROM database_instances WHERE project_id = 'proj-k-stub'`).
		Scan(&reason, &stage, &step, &rollback, &current); err != nil {
		t.Fatal(err)
	}
	if reason != "" || stage != "" || step != "" || rollback != "" || current != "" {
		t.Fatalf("the filled stub keeps %q %q %q %q %q", reason, stage, step, rollback, current)
	}
}

// A read replica never fills a stub: it is refused and the stub stays as it was.
func TestAReplicaAddNeverFillsAStub(t *testing.T) {
	store, org := budgetOrg(t, 20000)
	container := seedContainer(t, store, org)
	seedStub(t, store, container, "proj-l-stub", org)
	replica := instanceRow("proj-l-replica", org)
	replica.Kind, replica.SourceProjectID = domain.KindReadReplica, "proj-l-stub"
	id, err := fillOf(store, container, replica, true)
	if err == nil || id == "proj-l-stub" {
		t.Fatalf("a replica add into a container holding a stub answered %q, %v", id, err)
	}
	var status, tier string
	var noDatabase bool
	if err := store.db.QueryRow(`SELECT status, tier, no_database FROM database_instances WHERE project_id = 'proj-l-stub'`).Scan(&status, &tier, &noDatabase); err != nil {
		t.Fatal(err)
	}
	if status != string(domain.StatusActive) || !noDatabase {
		t.Fatalf("the stub changed: %s %s %v", status, tier, noDatabase)
	}
}

func TestConcurrentFirstAddsIntoAStubHaveOneWinner(t *testing.T) {
	store, org := budgetOrg(t, 5000)
	container := seedContainer(t, store, org)
	seedStub(t, store, container, "proj-i-stub", org)
	steps := make([]func() error, 6)
	for i := range steps {
		project := fmt.Sprintf("proj-i-racer%d", i)
		steps[i] = func() error { _, err := fillOf(store, container, instanceRow(project, org), false); return err }
	}
	oneWinnerOthersHaveADatabase(t, race(steps))
}

// F3: the method's own org lock. With the budget off no gate takes it, so only this method keeps two first adds apart.
func TestConcurrentFirstAddsHaveOneWinnerWithTheBudgetOff(t *testing.T) {
	store := testStore(t)
	org := creditPerson(t, store, "nolock")
	container := seedContainer(t, store, org)
	steps := make([]func() error, 8)
	for i := range steps {
		project := fmt.Sprintf("proj-j-racer%d", i)
		steps[i] = func() error { _, err := fillOf(store, container, instanceRow(project, org), false); return err }
	}
	oneWinnerOthersHaveADatabase(t, race(steps))
}

func oneWinnerOthersHaveADatabase(t *testing.T, results []error) {
	t.Helper()
	won := 0
	for i, err := range results {
		switch {
		case err == nil:
			won++
		case errors.Is(err, storage.ErrProjectHasDatabase):
		default:
			t.Fatalf("racer %d: unexpected error %v", i, err)
		}
	}
	if won != 1 {
		t.Fatalf("%d adds won, want exactly 1: %v", won, results)
	}
}

// A database added to a legacy project lives in a namespace of its own. Left alone in the container (the
// first database's row removed underneath it), it never renames the project's namespace or drives its status.
func TestASurvivingSecondDatabaseNeverDrivesItsLegacyContainer(t *testing.T) {
	store, org := budgetOrg(t, 4000)
	first := instanceRow("proj-first", org)
	if err := store.Create(first); err != nil {
		t.Fatalf("create the legacy project: %v", err)
	}
	container, err := store.ProjectForDatabase(context.Background(), first.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	second := inNamespace("proj-second", org, org+"-proj-second")
	if err := addMore(store, container.ID, second); err != nil {
		t.Fatalf("add the second database: %v", err)
	}
	if err := store.Delete(first.ProjectID); err != nil {
		t.Fatalf("remove the first row: %v", err)
	}

	second.Status, second.ProjectName = string(domain.StatusPaused), "renamed"
	if err := store.Update(second); err != nil {
		t.Fatalf("update the survivor: %v", err)
	}

	after, err := store.FindProject(context.Background(), container.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Namespace != container.Namespace || after.Status != container.Status || after.Name != container.Name {
		t.Fatalf("container %+v was driven by the surviving database, want it as it was: %+v", after, container)
	}
}

func TestALegacyProjectStillDrivesItsContainer(t *testing.T) {
	store, org := budgetOrg(t, 4000)
	only := instanceRow("proj-only", org)
	if err := store.Create(only); err != nil {
		t.Fatal(err)
	}
	only.ProjectName = "renamed"
	if err := store.Update(only); err != nil {
		t.Fatal(err)
	}
	container, err := store.ProjectForDatabase(context.Background(), only.ProjectID)
	if err != nil || container.Name != "renamed" || container.Namespace != only.Namespace {
		t.Fatalf("container %+v %v, want the legacy project's name mirrored", container, err)
	}
}

func TestSuspensionAndCreditPauseCoverEveryDatabaseOfAContainer(t *testing.T) {
	store, org := budgetOrg(t, 4000)
	container := seedContainer(t, store, org)
	for _, id := range []string{"proj-cover-1", "proj-cover-2"} {
		if err := addMore(store, container, inNamespace(id, org, org+"-"+id)); err != nil {
			t.Fatalf("add %s: %v", id, err)
		}
	}
	var owner string
	if err := store.db.QueryRow(`SELECT owner_id FROM orgs WHERE id = $1`, org).Scan(&owner); err != nil {
		t.Fatal(err)
	}

	owned, err := NewAdminConsole(store.db).OwnedProjects(context.Background(), owner)
	if err != nil || !slices.Contains(owned, "proj-cover-1") || !slices.Contains(owned, "proj-cover-2") {
		t.Fatalf("a suspension of the owner covers %v (%v), want both databases", owned, err)
	}
	held, err := NewCreditZeroStore(store).Holdings(context.Background(), org)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"proj-cover-1", "proj-cover-2"} {
		service := heldByID(held, id)
		if service.ContainerID != container || service.ProjectID != id {
			t.Fatalf("credit pause holds %+v for %s, want it as a database of %s", service, id, container)
		}
	}
}
