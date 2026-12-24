//go:build integration

package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// EXC-1258: a job name belongs to the function that declared it. Another function
// of the project cannot take it over by declaring the same name.

const ownerProject = "proj_owner"

func ownedJob(name, module string) CronJobRow {
	job := CronJobRow{Name: name, Schedule: json.RawMessage(`{"kind":"interval","minutes":5}`)}
	job.FnRef.ModuleName, job.FnRef.ExportName = module, "run"
	return job
}

func syncJobs(t *testing.T, db *sql.DB, functionID string, gone OwnerGone, jobs ...CronJobRow) error {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := SyncCronJobs(context.Background(), tx, ownerProject, functionID, jobs, gone); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// owners reads which function owns each job of the project.
func owners(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query(`SELECT name, function_id FROM excalibase.excalibase_cron_jobs WHERE project_id = $1`, ownerProject)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	got := map[string]string{}
	for rows.Next() {
		var name, owner string
		if err := rows.Scan(&name, &owner); err != nil {
			t.Fatal(err)
		}
		got[name] = owner
	}
	return got
}

func assertNameTaken(t *testing.T, err error, name string) {
	t.Helper()
	var taken *CronNameTakenError
	if !errors.As(err, &taken) || taken.Name != name {
		t.Fatalf("got %v, want the name %q refused", err, name)
	}
}

func nobodyGone(string) (bool, error) { return false, nil }

func TestCronNames_BelongToTheFunctionThatDeclaredThem(t *testing.T) {
	db, teardown := setupSchedulerPG(t)
	defer teardown()
	if err := syncJobs(t, db, "a", nobodyGone, ownedJob("tick", "a")); err != nil {
		t.Fatal(err)
	}
	if err := syncJobs(t, db, "b", nobodyGone, ownedJob("kept", "b")); err != nil {
		t.Fatal(err)
	}

	// B's refused deploy changes nothing: neither A's job nor B's own.
	assertNameTaken(t, syncJobs(t, db, "b", nobodyGone, ownedJob("new", "b"), ownedJob("tick", "b")), "tick")
	if got := owners(t, db); len(got) != 2 || got["tick"] != "a" || got["kept"] != "b" {
		t.Fatalf("after a refused deploy: %v", got)
	}

	// The owner redeploys its own name, then renames it, which frees it.
	if err := syncJobs(t, db, "a", nobodyGone, ownedJob("tick", "a")); err != nil {
		t.Fatalf("owner redeploy: %v", err)
	}
	if err := syncJobs(t, db, "a", nobodyGone, ownedJob("tock", "a")); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := syncJobs(t, db, "b", nobodyGone, ownedJob("tick", "b")); err != nil {
		t.Fatalf("a freed name: %v", err)
	}
}

func TestCronNames_ARowWithoutAnOwnerOrOfADeletedFunctionIsTaken(t *testing.T) {
	db, teardown := setupSchedulerPG(t)
	defer teardown()
	for name, owner := range map[string]string{"legacy": "", "orphan": "deleted"} {
		if _, err := db.Exec(`INSERT INTO excalibase.excalibase_cron_jobs
			(name, project_id, function_id, module_name, export_name, args, schedule)
			VALUES ($1, $2, $3, 'x', 'run', '{}', '{}')`, name, ownerProject, owner); err != nil {
			t.Fatal(err)
		}
	}
	gone := func(id string) (bool, error) { return id == "deleted", nil }

	if err := syncJobs(t, db, "b", gone, ownedJob("legacy", "b"), ownedJob("orphan", "b")); err != nil {
		t.Fatal(err)
	}
	if got := owners(t, db); got["legacy"] != "b" || got["orphan"] != "b" {
		t.Fatalf("owners: %v", got)
	}
}

func TestCronNames_AnOwnerThatCannotBeLookedUpKeepsItsName(t *testing.T) {
	db, teardown := setupSchedulerPG(t)
	defer teardown()
	if err := syncJobs(t, db, "a", nobodyGone, ownedJob("tick", "a")); err != nil {
		t.Fatal(err)
	}
	broken := errors.New("store down")
	err := syncJobs(t, db, "b", func(string) (bool, error) { return true, broken }, ownedJob("tick", "b"))
	if !errors.Is(err, broken) || owners(t, db)["tick"] != "a" {
		t.Fatalf("got %v, owners %v", err, owners(t, db))
	}
}

// Two deploys declaring one name at the same moment: the second waits for the
// first and is refused if it commits, and gets the name if it does not.
func TestCronNames_TwoDeploysAtOnce_TheFirstCommits(t *testing.T) {
	db, teardown := setupSchedulerPG(t)
	defer teardown()
	first, second := startTwoDeploys(t, db)
	if err := first.Commit(); err != nil {
		t.Fatal(err)
	}
	assertNameTaken(t, <-second, "tick")
	if got := owners(t, db)["tick"]; got != "a" {
		t.Fatalf("owner %q, want a", got)
	}
}

func TestCronNames_TwoDeploysAtOnce_TheFirstRollsBack(t *testing.T) {
	db, teardown := setupSchedulerPG(t)
	defer teardown()
	first, second := startTwoDeploys(t, db)
	if err := first.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if got := owners(t, db)["tick"]; got != "b" {
		t.Fatalf("owner %q, want b", got)
	}
}

// startTwoDeploys leaves function a's sync of "tick" open and starts b's, which
// must wait for it. It returns a's transaction and b's outcome.
func startTwoDeploys(t *testing.T, db *sql.DB) (*sql.Tx, <-chan error) {
	t.Helper()
	ctx := context.Background()
	first, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := SyncCronJobs(ctx, first, ownerProject, "a", []CronJobRow{ownedJob("tick", "a")}, nobodyGone); err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	go func() { second <- syncJobs(t, db, "b", nobodyGone, ownedJob("tick", "b")) }()
	select {
	case err := <-second:
		t.Fatalf("the second deploy did not wait: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	return first, second
}
