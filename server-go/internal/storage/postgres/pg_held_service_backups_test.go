//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

func heldStart(id, container, database string) storage.HeldServiceBackupStart {
	return storage.HeldServiceBackupStart{ID: id, ContainerID: container, ServiceID: database, Kind: "database", Type: "pg_dump",
		Location: "s3://b/database/" + container + "/" + database + "/" + id + ".dump"}
}

func TestAHeldBackupStartsRunningInTheRetainedTableForTheRetentionPeriod(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-held", "org-1")
	container := containerIDOf(t, store, "proj-held")

	if err := store.BeginHeldServiceBackup(context.Background(), heldStart("hb-1", container, "proj-held")); err != nil {
		t.Fatal(err)
	}
	got := retainedRowOf(t, store, "hb-1")
	if got.containerID != container || got.orgID != "org-1" || got.name != "Name proj-held" || got.kind != "database" ||
		got.serviceID != "proj-held" || got.kindOfBackup != "pg_dump" || got.status != "RUNNING" || got.location != heldStart("hb-1", container, "proj-held").Location {
		t.Fatalf("the record names what a restore and the purge need: %+v", got)
	}
	if got.untilMinusDeleted != storage.RetainedServiceBackupPeriod {
		t.Fatalf("held for %s, want %s", got.untilMinusDeleted, storage.RetainedServiceBackupPeriod)
	}
}

func TestAHeldBackupOfADatabaseInAnotherContainerIsRefused(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-mine", "org-1")
	oldInsert(t, store, "proj-other", "org-2")
	other := containerIDOf(t, store, "proj-other")

	err := store.BeginHeldServiceBackup(context.Background(), heldStart("hb-x", other, "proj-mine"))
	if !errors.Is(err, storage.ErrHeldBackupServiceGone) {
		t.Fatalf("a database outside the container is refused, got %v", err)
	}
	if syncInt(t, store, `SELECT count(*) FROM retained_service_backups`) != 0 {
		t.Fatal("nothing is recorded")
	}
}

func TestAHeldBackupFinishesOrFailsOnlyWhileRunning(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-fin", "org-1")
	container := containerIDOf(t, store, "proj-fin")
	ctx := context.Background()
	for _, id := range []string{"hb-ok", "hb-bad"} {
		if err := store.BeginHeldServiceBackup(ctx, heldStart(id, container, "proj-fin")); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.FinishHeldServiceBackup(ctx, "hb-ok", 1234); err != nil {
		t.Fatal(err)
	}
	if err := store.FailHeldServiceBackup(ctx, "hb-bad", "pg_dump: exited 1"); err != nil {
		t.Fatal(err)
	}
	if got := retainedRowOf(t, store, "hb-ok"); got.status != "COMPLETED" || got.size != 1234 {
		t.Fatalf("finished: %+v", got)
	}
	if got := retainedRowOf(t, store, "hb-bad"); got.status != "FAILED" ||
		syncString(t, store, `SELECT last_error FROM retained_service_backups WHERE id = 'hb-bad'`) != "pg_dump: exited 1" {
		t.Fatalf("failed: %+v", got)
	}
	if err := store.FinishHeldServiceBackup(ctx, "hb-bad", 1); !errors.Is(err, storage.ErrHeldBackupNotRunning) {
		t.Fatal("a FAILED backup never becomes COMPLETED")
	}
	if err := store.FailHeldServiceBackup(ctx, "hb-ok", "late"); !errors.Is(err, storage.ErrHeldBackupNotRunning) {
		t.Fatal("a COMPLETED backup never becomes FAILED")
	}
}

func TestSettlingFailsTheInterruptedBackupsAndReportsACompletedOne(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-set", "org-1")
	oldInsert(t, store, "proj-near", "org-1")
	container := containerIDOf(t, store, "proj-set")
	ctx := context.Background()
	if err := store.BeginHeldServiceBackup(ctx, heldStart("hb-cut", container, "proj-set")); err != nil {
		t.Fatal(err)
	}
	near := containerIDOf(t, store, "proj-near")
	if err := store.BeginHeldServiceBackup(ctx, heldStart("hb-near", near, "proj-near")); err != nil {
		t.Fatal(err)
	}

	completed, err := store.SettleHeldServiceBackups(ctx, "database", "proj-set")
	if err != nil || completed {
		t.Fatalf("nothing completed yet: %v %v", completed, err)
	}
	if retainedRowOf(t, store, "hb-cut").status != "FAILED" {
		t.Fatal("a backup left RUNNING by a stopped removal is FAILED, so the purge can remove its object")
	}
	if retainedRowOf(t, store, "hb-near").status != "RUNNING" {
		t.Fatal("another service's backup is left alone")
	}

	if err := store.BeginHeldServiceBackup(ctx, heldStart("hb-done", container, "proj-set")); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishHeldServiceBackup(ctx, "hb-done", 9); err != nil {
		t.Fatal(err)
	}
	if completed, err := store.SettleHeldServiceBackups(ctx, "database", "proj-set"); err != nil || !completed {
		t.Fatalf("a completed held backup is reported: %v %v", completed, err)
	}
}

// The record has no key to the container, so it never holds a legacy container back: the database's delete
// removes the container, and the backup stays listed for the org until its retention ends.
func TestAHeldBackupOutlivesTheLegacyContainerAndIsListedForTheOrg(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-last", "org-1")
	container := containerIDOf(t, store, "proj-last")
	ctx := context.Background()
	if err := store.BeginHeldServiceBackup(ctx, heldStart("hb-last", container, "proj-last")); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishHeldServiceBackup(ctx, "hb-last", 5); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("proj-last"); err != nil {
		t.Fatal(err)
	}
	if containerExists(t, store, container) {
		t.Fatal("the held backup does not keep the legacy container")
	}
	held, err := store.ListRetainedServiceBackups(ctx, "org-1")
	if err != nil || len(held) != 1 || held[0].ID != "hb-last" || held[0].Status != "COMPLETED" {
		t.Fatalf("the org lists its held backup: %+v %v", held, err)
	}
}

func heldAppStart(id, container, database, app string) storage.HeldServiceBackupStart {
	return storage.HeldServiceBackupStart{ID: id, ContainerID: container, DatabaseID: database, ServiceID: app, Kind: "app_disk", Type: "app_disk_tar",
		Location: "s3://b/app_disk/" + container + "/" + app + "/" + id + ".tar.gz"}
}

func TestAHeldBackupOfAnAppIsRecordedUnderTheAppAndNeedsItsDatabaseInTheContainer(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-app", "org-1")
	oldInsert(t, store, "proj-else", "org-2")
	container := containerIDOf(t, store, "proj-app")
	ctx := context.Background()

	if err := store.BeginHeldServiceBackup(ctx, heldAppStart("hb-app", container, "proj-app", "app-9")); err != nil {
		t.Fatal(err)
	}
	got := retainedRowOf(t, store, "hb-app")
	if got.serviceID != "app-9" || got.kind != "app_disk" || got.kindOfBackup != "app_disk_tar" || got.containerID != container || got.orgID != "org-1" || got.status != "RUNNING" {
		t.Fatalf("the record is the app's, in the container of its database: %+v", got)
	}
	// The control of the refusal below: the same record for the database in its own container is written.
	other := containerIDOf(t, store, "proj-else")
	if err := store.BeginHeldServiceBackup(ctx, heldAppStart("hb-x", other, "proj-app", "app-9")); !errors.Is(err, storage.ErrHeldBackupServiceGone) {
		t.Fatalf("an app of a database outside the container is refused, got %v", err)
	}
	if err := store.BeginHeldServiceBackup(ctx, heldAppStart("hb-y", container, "proj-gone", "app-9")); !errors.Is(err, storage.ErrHeldBackupServiceGone) {
		t.Fatalf("an unknown database is refused, got %v", err)
	}
	if syncInt(t, store, `SELECT count(*) FROM retained_service_backups`) != 1 {
		t.Fatal("only the first record is written")
	}
}

func TestSettlingAnAppsBackupsLeavesTheDatabasesAlone(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-both", "org-1")
	container := containerIDOf(t, store, "proj-both")
	ctx := context.Background()
	if err := store.BeginHeldServiceBackup(ctx, heldStart("hb-db", container, "proj-both")); err != nil {
		t.Fatal(err)
	}
	if err := store.BeginHeldServiceBackup(ctx, heldAppStart("hb-app", container, "proj-both", "app-1")); err != nil {
		t.Fatal(err)
	}
	if completed, err := store.SettleHeldServiceBackups(ctx, "app_disk", "app-1"); err != nil || completed {
		t.Fatalf("%v %v", completed, err)
	}
	if retainedRowOf(t, store, "hb-app").status != "FAILED" || retainedRowOf(t, store, "hb-db").status != "RUNNING" {
		t.Fatal("settling an app's backup settles that app's only")
	}
}

func TestAHeldBackupOfAnAppWithNoDiskHasNoObject(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-nodisk", "org-1")
	container := containerIDOf(t, store, "proj-nodisk")
	ctx := context.Background()
	start := storage.HeldServiceBackupStart{ID: "hb-nd", ContainerID: container, DatabaseID: "proj-nodisk", ServiceID: "app-nd", Kind: "app_disk", Type: "app_no_disk"}
	if err := store.BeginHeldServiceBackup(ctx, start); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishHeldServiceBackup(ctx, "hb-nd", 0); err != nil {
		t.Fatal(err)
	}
	if got := retainedRowOf(t, store, "hb-nd"); got.status != "COMPLETED" || got.location != "" || got.kindOfBackup != "app_no_disk" {
		t.Fatalf("%+v", got)
	}
}

func TestSettlingTakesAFinalFailureAsDoneButNotAnOtherOne(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-final", "org-1")
	container := containerIDOf(t, store, "proj-final")
	ctx := context.Background()
	for id, reason := range map[string]string{"hb-final": "final: the dump is over the held backup size cap", "hb-skipped": "skipped: no platform backup store is configured", "hb-soft": "bucket went away"} {
		app := "app-" + id
		if err := store.BeginHeldServiceBackup(ctx, heldAppStart(id, container, "proj-final", app)); err != nil {
			t.Fatal(err)
		}
		if err := store.FailHeldServiceBackup(ctx, id, reason); err != nil {
			t.Fatal(err)
		}
		done, err := store.SettleHeldServiceBackups(ctx, "app_disk", app)
		if err != nil {
			t.Fatal(err)
		}
		if want := id != "hb-soft"; done != want {
			t.Fatalf("%s: done = %v, want %v", id, done, want)
		}
	}
}
