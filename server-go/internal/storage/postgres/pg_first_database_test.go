//go:build integration

package postgres

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// An organization at zero credit that never had a database may make the one Free database (EXC-1382).

var firstDatabaseMigrations = []string{"migrations/000218_org_first_database.up.sql",
	"migrations/000219_org_first_database_trigger.up.sql", "migrations/000220_org_first_database_mark.up.sql"}

var engines = []string{"postgres", "mysql", "documentdb"}

// neverHadOne is a Free org whose credit is used up and that never had a database.
func neverHadOne(t *testing.T, person string) (*Store, string) {
	t.Helper()
	store, org := zeroStore(t, person)
	fund(t, store, org, 5)
	drain(t, store, org)
	return store, org
}

// building is the row a create writes: a database on its way up.
func firstDB(project, org, engine string) *domain.DatabaseInstance {
	row := instanceRow(project, org)
	row.Status = string(domain.StatusProvisioning)
	switch engine {
	case "mysql":
		row.DBType = domain.MySQL
	case "documentdb":
		row.DocumentDB = true
	}
	return row
}

func putStatus(t *testing.T, store *Store, project, status string) {
	t.Helper()
	row, err := store.FindByProjectID(project)
	if err != nil || row == nil {
		t.Fatalf("find %s: %v", project, err)
	}
	from := row.Status
	row.Status = status
	if err := store.UpdateIfStatus(row, from); err != nil {
		t.Fatalf("%s from %s to %s: %v", project, from, status, err)
	}
}

func activate(t *testing.T, store *Store, project string) { putStatus(t, store, project, "ACTIVE") }

func purge(t *testing.T, store *Store, project string) {
	t.Helper()
	if err := store.Delete(project); err != nil {
		t.Fatalf("delete %s: %v", project, err)
	}
}

func hadDatabase(t *testing.T, store *Store, org string) bool {
	t.Helper()
	var had bool
	if err := store.seed().QueryRow(`SELECT first_database_at IS NOT NULL FROM orgs WHERE id = $1`, org).Scan(&had); err != nil {
		t.Fatalf("read the mark of %s: %v", org, err)
	}
	return had
}

func wantCreditRefusal(t *testing.T, err error, step string) {
	t.Helper()
	if !isCreditRefusal(err) {
		t.Fatalf("%s: want a credit refusal, got %v", step, err)
	}
}

func emptyProject(t *testing.T, store *Store, project, org string) {
	t.Helper()
	row := instanceRow(project, org)
	row.NoDatabase, row.DBType = true, ""
	if err := store.Create(row); err != nil {
		t.Fatalf("empty project %s: %v", project, err)
	}
}

// startAdd is what the API, the Studio and MCP's add a database all write first.
func startAdd(store *Store, project, engine, from string) (*domain.DatabaseInstance, error) {
	row, err := store.FindByProjectID(project)
	if err != nil {
		return nil, err
	}
	want := firstDB(project, row.OrgID, engine)
	row.DBType, row.DocumentDB, row.Status, row.StorageSize = want.DBType, want.DocumentDB, want.Status, "5Gi"
	row.NoDatabase = true
	return row, store.StartDatabaseAdd(row, from, 10)
}

func finishAdd(t *testing.T, store *Store, row *domain.DatabaseInstance) {
	t.Helper()
	row.Status = "ACTIVE"
	if err := store.ActivateAddedDatabase(row, "PROVISIONING"); err != nil {
		t.Fatalf("activate the added database: %v", err)
	}
}

func TestFirstDatabaseAtZeroIsMadeOnceForEveryEngine(t *testing.T) {
	for _, engine := range engines {
		t.Run(engine, func(t *testing.T) {
			store, org := neverHadOne(t, "fa"+engine)
			if err := store.Create(firstDB("proj-fa-a", org, engine)); err != nil {
				t.Fatalf("the one Free database: %v", err)
			}
			if hadDatabase(t, store, org) {
				t.Fatal("a database not yet running does not use the right up")
			}
			activate(t, store, "proj-fa-a")
			if !hadDatabase(t, store, org) {
				t.Fatal("a running database is remembered")
			}
			wantCreditRefusal(t, store.Create(firstDB("proj-fa-b", org, engine)), "a second database")
			purge(t, store, "proj-fa-a")
			wantCreditRefusal(t, store.Create(firstDB("proj-fa-b", org, engine)), "after a delete and purge")
			restored := firstDB("proj-fa-r", org, engine)
			restored.RestoredFromProjectID = "proj-fa-a"
			wantCreditRefusal(t, store.Create(restored), "a restore of a kept backup")
		})
	}
}

func TestFirstDatabaseAddedToAnEmptyProjectIsRememberedForEveryEngine(t *testing.T) {
	for _, engine := range engines {
		t.Run(engine, func(t *testing.T) {
			store, org := neverHadOne(t, "fe"+engine)
			emptyProject(t, store, "proj-fe-a", org)
			row, err := startAdd(store, "proj-fe-a", engine, "ACTIVE")
			if err != nil {
				t.Fatalf("add the one Free database: %v", err)
			}
			finishAdd(t, store, row)
			if !hadDatabase(t, store, org) {
				t.Fatal("an added database is remembered")
			}
			purge(t, store, "proj-fe-a")
			emptyProject(t, store, "proj-fe-b", org)
			_, err = startAdd(store, "proj-fe-b", engine, "ACTIVE")
			wantCreditRefusal(t, err, "add again after a purge")
		})
	}
}

// The release before this one activates an added database in two writes, the status first.
func TestFirstDatabaseIsRememberedFromThePreviousReleasesTwoWrites(t *testing.T) {
	store, org := neverHadOne(t, "fo")
	emptyProject(t, store, "proj-fo-a", org)
	for _, write := range []string{
		`UPDATE database_instances SET status = 'ACTIVE' WHERE project_id = 'proj-fo-a'`,
		`UPDATE database_instances SET no_database = FALSE WHERE project_id = 'proj-fo-a'`,
	} {
		if _, err := store.seed().Exec(write); err != nil {
			t.Fatal(err)
		}
	}
	if !hadDatabase(t, store, org) {
		t.Fatal("the second write sets the mark")
	}
}

func TestOnlyOneFirstDatabasePassesAtTheSameMoment(t *testing.T) {
	store, org := neverHadOne(t, "fc")
	emptyProject(t, store, "proj-fc-x", org)
	emptyProject(t, store, "proj-fc-y", org)
	add := func(project string) func() error {
		return func() error { _, err := startAdd(store, project, "postgres", "ACTIVE"); return err }
	}
	create := func(project string) func() error {
		return func() error { return store.Create(firstDB(project, org, "postgres")) }
	}
	passed := 0
	for _, err := range race([]func() error{create("proj-fc-a"), create("proj-fc-b"), add("proj-fc-x"), add("proj-fc-y")}) {
		if err == nil {
			passed++
		} else if !isCreditRefusal(err) {
			t.Fatalf("the others are refused for the credit: %v", err)
		}
	}
	if passed != 1 {
		t.Fatalf("%d of four passed, want 1", passed)
	}
}

func TestAFailedFirstDatabaseDoesNotUseTheRightUp(t *testing.T) {
	store, org := neverHadOne(t, "fh")
	if err := store.Create(firstDB("proj-fh-a", org, "postgres")); err != nil {
		t.Fatal(err)
	}
	putStatus(t, store, "proj-fh-a", "FAILED")
	if err := store.Create(firstDB("proj-fh-b", org, "postgres")); err != nil {
		t.Fatalf("after a create that failed: %v", err)
	}
	purge(t, store, "proj-fh-b") // deleted before it ever ran
	if err := store.Create(firstDB("proj-fh-c", org, "postgres")); err != nil {
		t.Fatalf("after a delete before it ran: %v", err)
	}
	activate(t, store, "proj-fh-c")
	_, err := startAdd(store, "proj-fh-a", "postgres", "FAILED")
	wantCreditRefusal(t, err, "retry of the failed one after another ran")
	purge(t, store, "proj-fh-c")
	_, err = startAdd(store, "proj-fh-a", "postgres", "FAILED")
	wantCreditRefusal(t, err, "retry after the other was purged")
}

func TestAFailedFirstDatabaseCanBeRetried(t *testing.T) {
	store, org := neverHadOne(t, "fk")
	if err := store.Create(firstDB("proj-fk-a", org, "postgres")); err != nil {
		t.Fatal(err)
	}
	putStatus(t, store, "proj-fk-a", "FAILED")
	if _, err := startAdd(store, "proj-fk-a", "postgres", "FAILED"); err != nil {
		t.Fatalf("retry on a cluster: %v", err)
	}
}

// The single-host retry moves the failed row itself back to PROVISIONING.
func TestAFailedFirstDatabaseCanBeRetriedOnOneHost(t *testing.T) {
	store, org := neverHadOne(t, "fs")
	if err := store.Create(firstDB("proj-fs-a", org, "postgres")); err != nil {
		t.Fatal(err)
	}
	putStatus(t, store, "proj-fs-a", "FAILED")
	row, err := store.FindByProjectID("proj-fs-a")
	if err != nil {
		t.Fatal(err)
	}
	row.Status = "PROVISIONING"
	if err := store.UpdateIfStatusWithinOrgLimit(row, "FAILED", 10); err != nil {
		t.Fatalf("retry on one host: %v", err)
	}
}

func TestADeletedFirstDatabaseComesBackAsItselfAndNoSecondOneIsMade(t *testing.T) {
	store, org := neverHadOne(t, "fb")
	if err := store.Create(firstDB("proj-fb-a", org, "postgres")); err != nil {
		t.Fatal(err)
	}
	activate(t, store, "proj-fb-a")
	putStatus(t, store, "proj-fb-a", "PENDING_DELETION")
	wantCreditRefusal(t, store.Create(firstDB("proj-fb-b", org, "postgres")), "while it waits for deletion")
	activate(t, store, "proj-fb-a")
}

func TestOnlyTheOneFreeSizeIsOpenAtZero(t *testing.T) {
	store, org := neverHadOne(t, "fz")
	standard := firstDB("proj-fz-s", org, "postgres")
	standard.Tier = domain.Standard
	wantCreditRefusal(t, store.Create(standard), "a Standard database")
	copies := firstDB("proj-fz-c", org, "postgres")
	two := 2
	copies.Copies = &two
	wantCreditRefusal(t, store.Create(copies), "two copies")
	for _, size := range []string{"6Gi", "100000Gi"} {
		big := firstDB("proj-fz-b", org, "postgres")
		big.StorageSize = size
		wantCreditRefusal(t, store.Create(big), "a disk of "+size)
	}
	if _, err := store.seed().Exec(`UPDATE orgs SET tier = 'STANDARD' WHERE id = $1`, org); err != nil {
		t.Fatal(err)
	}
	wantCreditRefusal(t, store.Create(firstDB("proj-fz-o", org, "postgres")), "an org on Standard")
}

func TestFirstDatabaseAtZeroCountsOnTopOfWhatAppsHold(t *testing.T) {
	store, org := neverHadOne(t, "fd")
	emptyProject(t, store, "proj-fd-a", org)
	if _, err := store.seed().Exec(`INSERT INTO apps (project_id, id, name, status, version, doc) VALUES ('proj-fd-a', 'web', 'web', 'running', 1,
		'{"tier":"FREE","replicas":0,"status":"running","disk":{"size":"22Gi"}}')`); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(firstDB("proj-fd-b", org, "postgres")); err != nil {
		t.Fatalf("22 GiB of app disk held, over the allowance: %v", err)
	}
}

func TestAtZeroADiskGrowthIsStillRefusedToAnOrgThatNeverHadADatabase(t *testing.T) {
	store, org := neverHadOne(t, "fg")
	row := firstDB("proj-fg-a", org, "postgres")
	row.StorageSize = "4Gi"
	if err := store.Create(row); err != nil {
		t.Fatal(err)
	}
	wantCreditRefusal(t, store.UpdateStorageSizeIfStatus("proj-fg-a", "5Gi", "PROVISIONING"), "a disk that grows")
}

func TestTheRightStaysWithTheOrgAndOtherOrgsAreNotTouched(t *testing.T) {
	store, org := neverHadOne(t, "ft")
	other := creditPerson(t, store, "fu")
	fund(t, store, other, 5)
	drain(t, store, other)
	if err := store.Create(firstDB("proj-ft-a", org, "postgres")); err != nil {
		t.Fatal(err)
	}
	activate(t, store, "proj-ft-a")
	purge(t, store, "proj-ft-a")
	if _, err := store.seed().Exec(`UPDATE orgs SET owner_id = 'fu' WHERE id = $1`, org); err != nil {
		t.Fatal(err)
	}
	wantCreditRefusal(t, store.Create(firstDB("proj-ft-b", org, "postgres")), "after a handover")
	if err := store.Create(firstDB("proj-fu-a", other, "postgres")); err != nil {
		t.Fatalf("another org's right: %v", err)
	}
}

// A second org of the same person has no credit account, so it is not at zero.
func TestASecondOrgOfTheSamePersonIsNotAtZero(t *testing.T) {
	store, _ := neverHadOne(t, "f2")
	if err := store.CreateOrgWithOwner(context.Background(), ownedOrg("org-f2b", "org-f2b", "f2", domain.Free), 5); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(firstDB("proj-f2-a", "org-f2b", "postgres")); err != nil {
		t.Fatalf("no account, nothing to run out of: %v", err)
	}
}

func TestADatabaseMadeWhileCreditWasBackIsRemembered(t *testing.T) {
	store, org := neverHadOne(t, "fr")
	fund(t, store, org, 5)
	if err := store.Create(firstDB("proj-fr-a", org, "postgres")); err != nil {
		t.Fatal(err)
	}
	activate(t, store, "proj-fr-a")
	drain(t, store, org)
	purge(t, store, "proj-fr-a")
	wantCreditRefusal(t, store.Create(firstDB("proj-fr-b", org, "postgres")), "after credit came back and went")
}

// The mark and the running database are one transaction: a change that dies marks nothing.
func TestAChangeThatDiesHalfwayLeavesNoMark(t *testing.T) {
	store, org := neverHadOne(t, "fm")
	if err := store.Create(firstDB("proj-fm-a", org, "postgres")); err != nil {
		t.Fatal(err)
	}
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE database_instances SET status = 'ACTIVE' WHERE project_id = 'proj-fm-a'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if hadDatabase(t, store, org) {
		t.Fatal("a rolled back activation marked the org")
	}
}

func runMigration(t *testing.T, store *Store) error {
	t.Helper()
	return runFiles(t, store, firstDatabaseMigrations)
}

func runFiles(t *testing.T, store *Store, files []string) error {
	t.Helper()
	for _, file := range files {
		up, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.seed().Exec(string(up)); err != nil {
			return err
		}
	}
	return nil
}

func dropMark(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.seed().Exec(`DROP TRIGGER IF EXISTS org_first_database ON database_instances; ALTER TABLE orgs DROP COLUMN IF EXISTS first_database_at`); err != nil {
		t.Fatal(err)
	}
}

func TestTheFirstDatabaseMigrationMarksOnlyTheOrgsThatExist(t *testing.T) {
	store, before := neverHadOne(t, "fq")
	dropMark(t, store)
	if err := runMigration(t, store); err != nil {
		t.Fatal(err)
	}
	if !hadDatabase(t, store, before) {
		t.Fatal("an org that existed counts as having had a database")
	}
	after := creditPerson(t, store, "fq2")
	if hadDatabase(t, store, after) {
		t.Fatal("an org made after the migration is marked")
	}
	wantCreditRefusal(t, func() error {
		fund(t, store, before, 5)
		drain(t, store, before)
		return store.Create(firstDB("proj-fq-a", before, "postgres"))
	}(), "an org from before the change")
}

func TestTheFirstDatabaseMigrationGivesUpRatherThanWaitAndCanRunAgain(t *testing.T) {
	store := testStore(t)
	dropMark(t, store)
	blocker, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback() //nolint:errcheck // already rolled back below
	if _, err := blocker.Exec(`LOCK TABLE orgs IN ACCESS SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	err = runMigration(t, store)
	if err == nil || !strings.Contains(err.Error(), "lock timeout") || time.Since(started) > 30*time.Second {
		t.Fatalf("want a lock timeout, got %v after %s", err, time.Since(started))
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := runMigration(t, store); err != nil {
		t.Fatalf("run again: %v", err)
	}
}

// A deploy that stops between two of the files keeps serving: an org made meanwhile, whose first database runs before
// the rest is applied, has had its one database too.
func TestAFirstDatabaseThatRunsBetweenTheMigrationFilesIsRemembered(t *testing.T) {
	store := testStore(t)
	for stop := 1; stop < len(firstDatabaseMigrations); stop++ {
		dropMark(t, store)
		if err := runFiles(t, store, firstDatabaseMigrations[:stop]); err != nil {
			t.Fatal(err)
		}
		person := fmt.Sprintf("fx%d", stop)
		org, project := creditPerson(t, store, person), "proj-"+person
		fund(t, store, org, 5)
		if err := store.Create(firstDB(project, org, "postgres")); err != nil {
			t.Fatal(err)
		}
		activate(t, store, project)
		purge(t, store, project)
		if err := runFiles(t, store, firstDatabaseMigrations[stop:]); err != nil {
			t.Fatal(err)
		}
		if !hadDatabase(t, store, org) {
			t.Errorf("stopped after %d files: the database that ran meanwhile is forgotten", stop)
		}
	}
}

// A write to a database is under way while the migration waits for that table: requests read orgs meanwhile, and a
// retry, which writes the database first and reads its org second, does not deadlock with it.
func TestTheFirstDatabaseMigrationHoldsNoOrgWhileItWaitsForADatabase(t *testing.T) {
	store, org := neverHadOne(t, "fw")
	if err := store.Create(firstDB("proj-fw-a", org, "postgres")); err != nil {
		t.Fatal(err)
	}
	putStatus(t, store, "proj-fw-a", "FAILED")
	dropMark(t, store)
	retry, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer retry.Rollback() //nolint:errcheck // committed below
	if _, err := reopenFailedRow(retry, "proj-fw-a", domain.Free); err != nil {
		t.Fatal(err)
	}
	migrated := make(chan error, 1)
	go func() { migrated <- runMigration(t, store) }()
	waiting := `SELECT count(*) FROM pg_locks WHERE NOT granted AND relation = 'database_instances'::regclass`
	for deadline, seen := time.Now().Add(8*time.Second), 0; seen == 0; time.Sleep(20 * time.Millisecond) {
		if err := store.seed().QueryRow(waiting).Scan(&seen); err != nil || time.Now().After(deadline) {
			t.Fatalf("the migration does not wait for the write: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var tier string
	if err := store.db.QueryRowContext(ctx, `SELECT tier FROM orgs WHERE id = $1`, org).Scan(&tier); err != nil {
		t.Fatalf("a request waits for the migration: %v", err)
	}
	if err := retry.QueryRow(`SELECT tier FROM orgs WHERE id = $1`, org).Scan(&tier); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if err := retry.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-migrated; err != nil || !hadDatabase(t, store, org) {
		t.Fatalf("the migration: %v", err)
	}
}

func TestTheReportShowsTheOneFreeDatabaseAnOrgAtZeroMayMake(t *testing.T) {
	store, org := neverHadOne(t, "fp")
	report, err := store.PlanBudgetReport(context.Background(), org)
	if err != nil || report.Left.DiskBytes != 5<<30 {
		t.Fatalf("5 GiB of disk left for the one database: %+v %v", report.Left, err)
	}
	if err := store.Create(firstDB("proj-fp-a", org, "postgres")); err != nil {
		t.Fatal(err)
	}
	activate(t, store, "proj-fp-a")
	purge(t, store, "proj-fp-a")
	if report, err = store.PlanBudgetReport(context.Background(), org); err != nil || report.Left.DiskBytes != 0 {
		t.Fatalf("none left once it had one: %+v %v", report.Left, err)
	}
}
