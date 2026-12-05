//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

const insertBackupSQL = `INSERT INTO service_backups (id, container_id, kind, service_id, type, status, size_bytes, location) VALUES ($1, $2, 'valkey', 'vk-1', 'full', 'COMPLETED', 42, $3)`

type retainedRow struct {
	id, containerID, orgID, name, kind, serviceID, kindOfBackup, status, location string
	size                                                                          int64
	untilMinusDeleted                                                             time.Duration
}

func deleteWithChoice(t *testing.T, store *Store, container string, choice storage.BackupChoice) error {
	t.Helper()
	return store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.DeleteEmptyProject(context.Background(), container, choice)
	})
}

func retainedRowOf(t *testing.T, store *Store, id string) retainedRow {
	t.Helper()
	var r retainedRow
	var gap float64
	err := store.db.QueryRow(`SELECT id, container_id, org_id, container_name, kind, service_id, type, status, size_bytes, location,
		extract(epoch FROM retained_until - deleted_at) FROM retained_service_backups WHERE id = $1`, id).
		Scan(&r.id, &r.containerID, &r.orgID, &r.name, &r.kind, &r.serviceID, &r.kindOfBackup, &r.status, &r.size, &r.location, &gap)
	if err != nil {
		t.Fatalf("retained row %s: %v", id, err)
	}
	r.untilMinusDeleted = time.Duration(gap * float64(time.Second))
	return r
}

func liveBackups(t *testing.T, store *Store, container string) int {
	t.Helper()
	var n int
	mustScan(t, store, &n, `SELECT count(*) FROM service_backups WHERE container_id = $1`, container)
	return n
}

func TestKeepingBackupsMovesThemToTheRetainedTableForFourteenDays(t *testing.T) {
	store, org := zeroStore(t, "ka")
	container := containerWithServiceRows(t, store, org)
	mustExec(t, store, insertBackupSQL, "bk-keep-1", container, "s3://b/keep-1")

	if err := deleteWithChoice(t, store, container, storage.KeepBackups); err != nil {
		t.Fatalf("keeping the backups must let the container go: %v", err)
	}
	if containerExists(t, store, container) || liveBackups(t, store, container) != 0 {
		t.Fatal("the container and its live backup rows are gone")
	}
	got := retainedRowOf(t, store, "bk-keep-1")
	if got.containerID != container || got.orgID != org || got.name == "" || got.kind != "valkey" || got.serviceID != "vk-1" ||
		got.kindOfBackup != "full" || got.status != "COMPLETED" || got.size != 42 || got.location != "s3://b/keep-1" {
		t.Fatalf("the record keeps what a restore needs: %+v", got)
	}
	if got.untilMinusDeleted != storage.RetainedServiceBackupPeriod {
		t.Fatalf("retained for %s, want %s", got.untilMinusDeleted, storage.RetainedServiceBackupPeriod)
	}
}

func TestDeletingBackupsLeavesThemDueAtOnceSoTheirObjectsAreNotOrphaned(t *testing.T) {
	store, org := zeroStore(t, "kb")
	container := containerWithServiceRows(t, store, org)
	mustExec(t, store, insertBackupSQL, "bk-del-1", container, "s3://b/del-1")

	if err := deleteWithChoice(t, store, container, storage.DeleteBackups); err != nil {
		t.Fatal(err)
	}
	if got := retainedRowOf(t, store, "bk-del-1"); got.untilMinusDeleted != 0 || got.location != "s3://b/del-1" {
		t.Fatalf("a deleted backup is due at once and keeps its location for the purge: %+v", got)
	}
	due, err := store.DueRetainedServiceBackups(context.Background(), 10)
	if err != nil || len(due) != 1 || due[0].ID != "bk-del-1" {
		t.Fatalf("due = %v, err = %v", due, err)
	}
}

func TestADeleteWithoutBackupsWritesNothingRetained(t *testing.T) {
	store, org := zeroStore(t, "kc")
	container := containerOnly(t, store, org, "ACTIVE")
	if err := deleteWithChoice(t, store, container, storage.KeepBackups); err != nil {
		t.Fatal(err)
	}
	var n int
	mustScan(t, store, &n, `SELECT count(*) FROM retained_service_backups WHERE container_id = $1`, container)
	if n != 0 {
		t.Fatalf("%d retained rows for a container that had no backup", n)
	}
}

// A real conflict still refuses, and nothing is moved: the backups stay live with their container.
func TestARefusedDeleteLeavesTheBackupsWhereTheyWere(t *testing.T) {
	store, org := zeroStore(t, "kd")
	container := containerWithPause(t, store, org)
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, version, doc, container_id) VALUES ('db-held', 'a1', 'a1', 'RUNNING', 1, '{}'::jsonb, $1)`, container)
	mustExec(t, store, insertBackupSQL, "bk-held", container, "s3://b/held")

	err := deleteWithChoice(t, store, container, storage.KeepBackups)
	if !errors.Is(err, storage.ErrContainerNotEmpty) {
		t.Fatalf("err = %v, want ErrContainerNotEmpty", err)
	}
	var retained int
	mustScan(t, store, &retained, `SELECT count(*) FROM retained_service_backups WHERE container_id = $1`, container)
	if liveBackups(t, store, container) != 1 || retained != 0 {
		t.Fatalf("a refused delete moves nothing: live=%d retained=%d", liveBackups(t, store, container), retained)
	}
}

func TestAMissingContainerIsNotFoundNotAConflict(t *testing.T) {
	store, _ := zeroStore(t, "ke")
	if err := deleteWithChoice(t, store, "prj-doesnotexist", storage.KeepBackups); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("err = %v, want ErrContainerNotFound", err)
	}
}

// A backup written while the delete is under way used to slip in between the check and the delete and
// come back as a 500 from the foreign key. The delete now locks the container first, so the insert
// either lands before it (and is moved with the rest) or is refused by the foreign key after it.
func TestABackupInsertedDuringTheDeleteIsMovedNotAnError(t *testing.T) {
	store, org := zeroStore(t, "kf")
	container := containerOnly(t, store, org, "ACTIVE")
	ctx := context.Background()

	inserter, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer inserter.Rollback() //nolint:errcheck // a committed transaction ignores it
	if _, err := inserter.ExecContext(ctx, insertBackupSQL, "bk-race", container, "s3://b/race"); err != nil {
		t.Fatal(err)
	}

	var deleted sync.WaitGroup
	var deleteErr error
	deleted.Add(1)
	go func() {
		defer deleted.Done()
		deleteErr = deleteWithChoice(t, store, container, storage.KeepBackups)
	}()
	waitUntilALockWaiterExists(t, store)
	if err := inserter.Commit(); err != nil {
		t.Fatal(err)
	}
	deleted.Wait()

	if deleteErr != nil {
		t.Fatalf("a backup that raced the delete must not turn it into an error: %v", deleteErr)
	}
	if got := retainedRowOf(t, store, "bk-race"); got.containerID != container {
		t.Fatalf("the racing backup is kept with the rest: %+v", got)
	}
}

func waitUntilALockWaiterExists(t *testing.T, store *Store) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var waiting bool
		if err := store.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database())`).Scan(&waiting); err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		} else if waiting {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the delete never waited for the inserting transaction")
}

func TestTheRetainedPurgeStoreListsOnlyDueRowsAndDeletesOne(t *testing.T) {
	store, _ := zeroStore(t, "kg")
	mustExec(t, store, `INSERT INTO retained_service_backups (id, container_id, org_id, container_name, kind, service_id, location, taken_at, retained_until)
		VALUES ('r-due', 'c1', 'o1', 'n', 'valkey', 'v1', 's3://b/due', now(), now() - interval '1 hour'),
		       ('r-later', 'c1', 'o1', 'n', 'valkey', 'v1', 's3://b/later', now(), now() + interval '1 hour')`)
	due, err := store.DueRetainedServiceBackups(context.Background(), 10)
	if err != nil || len(due) != 1 || due[0].ID != "r-due" || due[0].Location != "s3://b/due" {
		t.Fatalf("due = %+v, err = %v", due, err)
	}
	if err := store.DeleteRetainedServiceBackup(context.Background(), "r-later"); err != nil {
		t.Fatal(err)
	}
	var kept int
	mustScan(t, store, &kept, `SELECT count(*) FROM retained_service_backups WHERE id = 'r-later'`)
	if kept != 1 {
		t.Fatal("a record whose retention has not ended is never deleted early")
	}
	if err := store.DeleteRetainedServiceBackup(context.Background(), "r-due"); err != nil {
		t.Fatal(err)
	}
	due, err = store.DueRetainedServiceBackups(context.Background(), 10)
	if err != nil || len(due) != 0 {
		t.Fatalf("after the delete: %+v %v", due, err)
	}
}

// A hundred rows that always fail must not keep a purgeable row out of the batch.
func TestRowsThatKeepFailingDoNotStarveTheOnesThatCanBePurged(t *testing.T) {
	store, _ := zeroStore(t, "kh")
	mustExec(t, store, `INSERT INTO retained_service_backups (id, container_id, org_id, kind, service_id, location, taken_at, retained_until)
		SELECT 'bad-' || n, 'c1', 'o1', 'valkey', 'v1', 's3://b/bad', now(), now() - interval '2 hours' + n * interval '1 second' FROM generate_series(1, 100) n`)
	mustExec(t, store, `INSERT INTO retained_service_backups (id, container_id, org_id, kind, service_id, location, taken_at, retained_until)
		VALUES ('good', 'c1', 'o1', 'valkey', 'v1', 's3://b/good', now(), now() - interval '1 minute')`)
	ctx := context.Background()
	first, err := store.DueRetainedServiceBackups(ctx, 100)
	if err != nil || len(first) != 100 || first[0].ID != "bad-1" {
		t.Fatalf("setup: the failing rows come first: %d rows, %v", len(first), err)
	}
	for _, row := range first {
		if err := store.RecordRetainedServiceBackupFailure(ctx, row.ID, "provider down", time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	next, err := store.DueRetainedServiceBackups(ctx, 100)
	if err != nil || len(next) != 1 || next[0].ID != "good" {
		t.Fatalf("after a failed pass the good row is in the batch: %+v %v", next, err)
	}
	stuck, err := store.StuckRetainedServiceBackups(ctx, 1)
	if err != nil || stuck != 100 {
		t.Fatalf("stuck = %d, %v", stuck, err)
	}
	if again, _ := store.StuckRetainedServiceBackups(ctx, 2); again != 0 {
		t.Fatalf("attempts are counted, one failure each: %d", again)
	}
	var reason string
	mustScan(t, store, &reason, `SELECT last_error FROM retained_service_backups WHERE id = 'bad-1'`)
	if reason != "provider down" {
		t.Fatalf("last_error = %q", reason)
	}
}

// DeleteProject maps a late backup to the typed refusal, and nothing else that names the container.
func TestDeleteProjectNamesALateBackupButNotOtherForeignKeyFailures(t *testing.T) {
	cases := map[string]struct {
		insert   string
		args     func(container string) []any
		isBackup bool
	}{
		"a backup": {insertBackupSQL, func(container string) []any { return []any{"bk-late", container, "s3://b/late"} }, true},
		"an app": {`INSERT INTO apps (project_id, id, name, status, version, doc, container_id) VALUES ('db-late', 'a1', 'a1', 'RUNNING', 1, '{}'::jsonb, $1)`,
			func(container string) []any { return []any{container} }, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			store, org := zeroStore(t, "ki")
			container := containerOnly(t, store, org, "ACTIVE")
			ctx := context.Background()
			late, err := store.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer late.Rollback() //nolint:errcheck // a committed transaction ignores it
			if _, err := late.ExecContext(ctx, tc.insert, tc.args(container)...); err != nil {
				t.Fatal(err)
			}
			var done sync.WaitGroup
			var deleteErr error
			done.Add(1)
			go func() {
				defer done.Done()
				deleteErr = store.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.DeleteProject(ctx, container) })
			}()
			waitUntilALockWaiterExists(t, store)
			if err := late.Commit(); err != nil {
				t.Fatal(err)
			}
			done.Wait()
			if deleteErr == nil || errors.Is(deleteErr, storage.ErrContainerHasBackups) != tc.isBackup {
				t.Fatalf("err = %v, want the backup refusal: %v", deleteErr, tc.isBackup)
			}
		})
	}
}
